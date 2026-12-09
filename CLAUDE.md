# Tuki — bot de WhatsApp (Go + whatsmeow)

Responder en español. Repo **público**: nunca versionar `.env`, `session.db` ni claves.
Despliega en **Railway** (servicio `sticker-audio-app`, Dockerfile) con cada push a `main`.

## Archivos
- `main.go` — conexión whatsmeow, recibe `STK-XXXXX` (regex), límite 15 pedidos/hora por chat, ignora mensajes de >10 min y grupos, procesa y envía. `ensureProcessed` cachea en bucket `stickers` bajo `<id>/v3/` (subir la versión si cambia el procesamiento para regenerar).
- `media.go` — `makeWebP` (imagen → **estático** con `cwebp`, <100 KB; video → **animado** con ffmpeg + `img2webp`, ≤10 s a 10 fps, apunta a <300 KB para ahorrar almacenamiento; si no baja, la mitad de los cuadros a 5 fps). En video aplica lo del editor (`edits.go`, `fetchVideoEdits`): capa de textos `overlay_path` (PNG 512×512 pegado con `overlay`) y fragmento `video_start` (`-ss`); si la migración 008 no está, sigue sin cambios. **Sticker sin sonido** (`audio_path` vacío): solo WebP y `sendSoundSticker` manda un `StickerMessage` normal (sin `sound-sha256`), `makeOgg` (Opus mono 48k, `loudnorm`, **`-map_metadata -1`**, recorte 10 s), `addExif` (JSON con `sound-sha256`, crea VP8X si falta).
- `makeThumb` (`media.go`): miniatura de la galería `<id>/v3/thumb.webp` (192 px, 5 fps, img2webp -q 20) desde los cuadros de `makeWebP`; se sube al procesar y guarda `thumb_path` (migración 018). Si falla, solo avisa en el log.
- `supabase.go` — cliente REST/Storage mínimo con la clave secreta (`GetSticker`, `Remove`).
- `process.go` — `POST /process/{id}` (Bearer `LINK_API_KEY`): la web avisa al crear y el bot procesa en segundo plano (2 a la vez). `ensureProcessed` (en `main.go`) bloquea por sticker, relee la fila, genera WebP + OGG + `audio.m4a` (`makeM4a`, AAC 48k para web/iOS) y al terminar **borra los originales** de `uploads` y marca `originals_deleted_at` (migración 009). Sin originales ya no se puede regenerar con otra versión (`v4`).
- `web.go` — HTTP en `$PORT`: `/health` y `/qr?key=QR_KEY` (QR de vinculación, se refresca solo).
- `mainbot.go` — **bot principal encendido/apagado desde /admin de la web, sin redeploy**: `GET /bot` (estado + QR en data URL) y `POST /bot {action: enable|disable|unlink}` (Bearer `LINK_API_KEY`). `POST /bot/deliver {code, phone?, lang?}` reenvía a mano un pedido que quedó sin entregar al chat que lo pidió (`requester_jid`) o a un número (resuelto con `IsOnWhatsApp`); solo para gente que escribió primero al bot. El interruptor vive en la tabla `settings` (`bot_enabled`, migración `007_settings.sql`); si nunca se tocó, manda `MAIN_BOT`. El bot publica `bot_state {connected, phone}` en cada conexión/desconexión: la web muestra "Recibir al instante" solo si está activado **y** conectado. Si WhatsApp cierra la sesión, se borra y vuelve a mostrar QR (ya no hace `os.Exit`).
- `links.go` — **envío con la cuenta del usuario** (modo principal hoy): `POST /link {code, mode: phone|qr, phone, lang}`, `GET /link/{id}` y `DELETE /link/{id}` (cancela una vinculación pendiente: botón "Generar otro código") (con `Authorization: Bearer LINK_API_KEY`, solo la web los llama). Crea un dispositivo temporal (SQLite en `$TMPDIR/tuki-links.db`, se borra al arrancar), vincula por código de 8 letras (`PairPhone`, display `Chrome (Linux)`) o QR, envía el sticker + texto al chat propio del usuario y siempre hace `Logout` + borra el dispositivo. `ManualHistorySyncDownload=true` (nunca baja chats). Límites: 3 min por sesión, 15 a la vez, una por pedido. **Pase Combo** (2026-12-08): `POST /link` acepta `codes` (hasta 29 pedidos más); tras vincular manda todos uno tras otro (1,5 s entre cada uno, 4 min de tope para el envío), un solo texto al final, y la sesión expone `total`/`done`. Estados: waiting → linked → sending → sent | failed | expired.
- `patch-whatsmeow.sh` — tras `go mod vendor`, hace que `send.go` trate `AudioStickerMessage` como sticker (mediatype). Obligatorio; el Dockerfile lo ejecuta.

## Idioma de las respuestas
`msgs` (es/en/pt/id) en `main.go`; `langOf` detecta indonesio si el mensaje trae "stiker" o empieza con "halo", portugués si el mensaje trae "figurinha" o empieza con "oi", inglés si trae "want my sticker" o empieza con "hi"/"hello" (el texto lo arma la web según el idioma). `POST /link` acepta cualquier `lang` que exista en `msgs` (si no, es).

## Descripción del sticker
EXIF: paquete `Tuki · wasap.site`, autor `Hecho en wasap.site` (es lo que WhatsApp muestra al tocar el sticker; no es clicable). El enlace clicable `https://wasap.site` va en el mensaje de texto que acompaña al sticker.

## Mensaje enviado
`Message{AudioStickerMessage: FutureProofMessage{Message: {StickerMessage{…, IsAnimated, Audio: StickerMessage_AudioMessage{AudioMessage{mimetype "audio/ogg; codecs=opus", Seconds, PTT:false}}}}}}`

## Variables
`SUPABASE_URL`, `SUPABASE_SECRET_KEY`, `LINK_API_KEY` (misma que en Vercel), `MAIN_BOT` (solo si nunca se usó el interruptor del admin; `false` = sin número propio del bot), `QR_KEY`, `ALLOW_SELF` (true mientras el bot use el número personal), `SESSION_DB` (Docker: `/data/session.db`, volumen), `OPEN_QR=false` en servidor, `LOG`, `DELETE_CHATS` (true = borra el chat en la cuenta del bot 8 s después de entregar; nunca el chat propio. Solo usar con número dedicado).

## Local
```bash
cp .env.example .env
go mod vendor && sh patch-whatsmeow.sh
go build -mod=vendor -o stickerbot . && ./stickerbot      # requiere ffmpeg y webp (brew)
go test -mod=vendor ./...
```
No correr el bot local y el de Railway con el mismo número a la vez (responderían dos veces).

## Lecciones
- Baileys no sirve para vincular (2026); whatsmeow maneja `companion_reg_refresh`.
- Audio con metadatos (MP3 de CapCut) → sticker mudo. Sticker animado con audio más largo que la animación → mudo (con animación de 10 s, el audio de 10 s suena; probado el 2026-12-01).
- Mucho intento fallido de vinculación → WhatsApp bloquea temporalmente "vincular nuevos dispositivos".
- Los stickers con sonido respetan el modo silencio del teléfono.
