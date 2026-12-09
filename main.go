// Bot de WhatsApp: recibe un código (STK-XXXX) y responde con el sticker con sonido.
package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
	_ "modernc.org/sqlite"
)

var (
	codeRe  = regexp.MustCompile(`(?i)\bSTK-[A-Z0-9]{4,8}\b`)
	supa    *Supa
	cli     *whatsmeow.Client
	log     waLog.Logger
	limiter = struct {
		sync.Mutex
		m map[string][]time.Time
	}{m: map[string][]time.Time{}}
	busy sync.Map // códigos en proceso
)

const maxPerHour = 15

func loadEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") || !strings.Contains(line, "=") {
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		if os.Getenv(k) == "" {
			os.Setenv(k, v)
		}
	}
}

func allowed(jid string) bool {
	limiter.Lock()
	defer limiter.Unlock()
	now := time.Now()
	var keep []time.Time
	for _, t := range limiter.m[jid] {
		if now.Sub(t) < time.Hour {
			keep = append(keep, t)
		}
	}
	if len(keep) >= maxPerHour {
		limiter.m[jid] = keep
		return false
	}
	limiter.m[jid] = append(keep, now)
	return true
}

// Mensajes del bot en español, inglés, portugués e indonesio. El idioma sale del texto que envía la web
// ("¡Hola! Quiero mi sticker…" / "Hi! I want my sticker…" / "Oi! Quero minha figurinha…" / "Halo! Aku mau stikerku…").
var msgs = map[string]map[string]string{
	"es": {
		"limit":     "⏳ Pediste muchos stickers seguidos. Intenta de nuevo en un rato.",
		"failed":    "😕 No pudimos preparar tu sticker. Vuelve a intentarlo desde la web.",
		"notfound":  "🤔 No encontramos ese código. Revisa que esté bien escrito o crea tu sticker en la web.",
		"preparing": "🎨 ¡Preparando tu sticker con sonido!",
		"done":      "✅ ¡Listo! Toca el 🔊 para escucharlo.\n⭐ Para guardarlo: mantenlo presionado → *Añadir a favoritos*.\n🎨 Crea más en https://wasap.site",
		"selfDone":  "✅ Tu sticker de wasap. Toca el 🔊 para escucharlo.\n⭐ Para guardarlo: mantenlo presionado → *Añadir a favoritos*.\n🎨 Crea más en https://wasap.site\nwasap ya cerró la sesión en tu WhatsApp.",
	},
	"en": {
		"limit":     "⏳ You requested a lot of stickers in a row. Please try again in a while.",
		"failed":    "😕 We couldn't prepare your sticker. Please try again from the website.",
		"notfound":  "🤔 We couldn't find that code. Check it's spelled right or create your sticker on the website.",
		"preparing": "🎨 Preparing your sticker with sound!",
		"done":      "✅ Done! Tap the 🔊 to listen.\n⭐ To save it: press and hold → *Add to favorites*.\n🎨 Make more at https://wasap.site",
		"selfDone":  "✅ Your wasap sticker. Tap the 🔊 to listen.\n⭐ To save it: press and hold → *Add to favorites*.\n🎨 Make more at https://wasap.site\nwasap has already logged out of your WhatsApp.",
	},
	"pt": {
		"limit":     "⏳ Você pediu muitas figurinhas seguidas. Tente de novo daqui a pouco.",
		"failed":    "😕 Não conseguimos preparar sua figurinha. Tente de novo pelo site.",
		"notfound":  "🤔 Não encontramos esse código. Confira se está certo ou crie sua figurinha no site.",
		"preparing": "🎨 Preparando sua figurinha com som!",
		"done":      "✅ Pronto! Toque no 🔊 para ouvir.\n⭐ Para guardar: toque e segure → *Favoritar*.\n🎨 Crie mais em https://wasap.site",
		"selfDone":  "✅ Sua figurinha do wasap. Toque no 🔊 para ouvir.\n⭐ Para guardar: toque e segure → *Favoritar*.\n🎨 Crie mais em https://wasap.site\nO wasap já desconectou do seu WhatsApp.",
	},
	"id": {
		"limit":     "⏳ Kamu meminta terlalu banyak stiker berturut-turut. Coba lagi sebentar lagi.",
		"failed":    "😕 Kami tidak bisa menyiapkan stikermu. Coba lagi dari situs web.",
		"notfound":  "🤔 Kode itu tidak ditemukan. Periksa penulisannya atau buat stikermu di situs web.",
		"preparing": "🎨 Menyiapkan stiker bersuaramu!",
		"done":      "✅ Selesai! Ketuk 🔊 untuk mendengarkan.\n⭐ Untuk menyimpan: tekan lama → *Tambahkan ke Favorit*.\n🎨 Buat lagi di https://wasap.site",
		"selfDone":  "✅ Stiker wasap-mu. Ketuk 🔊 untuk mendengarkan.\n⭐ Untuk menyimpan: tekan lama → *Tambahkan ke Favorit*.\n🎨 Buat lagi di https://wasap.site\nwasap sudah keluar dari WhatsApp-mu.",
	},
}

func langOf(text string) string {
	t := strings.ToLower(text)
	if strings.Contains(t, "stiker") || strings.HasPrefix(strings.TrimSpace(t), "halo") {
		return "id"
	}
	if strings.Contains(t, "figurinha") || strings.HasPrefix(strings.TrimSpace(t), "oi") {
		return "pt"
	}
	if strings.Contains(t, "want my sticker") || strings.HasPrefix(strings.TrimSpace(t), "hi") || strings.HasPrefix(strings.TrimSpace(t), "hello") {
		return "en"
	}
	return "es"
}

func reply(chat types.JID, text string) (whatsmeow.SendResponse, error) {
	return cli.SendMessage(context.Background(), chat, &waE2E.Message{Conversation: proto.String(text)})
}

// deleteChatLater borra el chat en la cuenta del BOT (su teléfono y dispositivos vinculados)
// unos segundos después de entregar el sticker. El usuario conserva su chat y su sticker.
// Solo se activa con DELETE_CHATS=true y nunca borra el chat propio ("Tú").
func deleteChatLater(chat types.JID, isSelfChat bool, last whatsmeow.SendResponse) {
	if os.Getenv("DELETE_CHATS") != "true" || isSelfChat || last.ID == "" {
		return
	}
	go func() {
		time.Sleep(8 * time.Second)
		key := &waCommon.MessageKey{RemoteJID: proto.String(chat.String()), FromMe: proto.Bool(true), ID: proto.String(last.ID)}
		patch := appstate.BuildDeleteChat(chat, last.Timestamp, key, true)
		if err := cli.SendAppState(context.Background(), patch); err != nil {
			log.Warnf("no se pudo borrar el chat %s: %v", chat, err)
			return
		}
		log.Infof("chat %s borrado tras enviar el sticker", chat)
	}()
}

func textOf(m *waE2E.Message) string {
	if t := m.GetConversation(); t != "" {
		return t
	}
	return m.GetExtendedTextMessage().GetText()
}

func handleMessage(evt *events.Message) {
	if cli == nil {
		return
	}
	own := cli.Store.ID
	if own == nil {
		return
	}
	isSelfChat := evt.Info.Chat.User == own.User || (cli.Store.LID.User != "" && evt.Info.Chat.User == cli.Store.LID.User)
	if evt.Info.IsFromMe && !(os.Getenv("ALLOW_SELF") == "true" && isSelfChat) {
		return
	}
	if evt.Info.IsGroup || time.Since(evt.Info.Timestamp) > 10*time.Minute {
		return
	}
	msgText := textOf(evt.Message)
	code := strings.ToUpper(codeRe.FindString(msgText))
	m := msgs[langOf(msgText)]
	if code == "" {
		return
	}
	if _, loaded := busy.LoadOrStore(code, true); loaded {
		return
	}
	defer busy.Delete(code)
	chat := evt.Info.Chat
	if !allowed(chat.String()) {
		reply(chat, m["limit"])
		return
	}
	if err := deliver(code, chat, m, isSelfChat); err != nil {
		log.Errorf("pedido %s: %v", code, err)
		supa.Patch("orders", "code=eq."+code, map[string]any{"status": "failed", "error": err.Error()})
		reply(chat, m["failed"])
	}
}

func deliver(code string, chat types.JID, m map[string]string, isSelfChat bool) error {
	order, err := supa.GetOrder(code)
	if err != nil {
		return err
	}
	if order == nil {
		reply(chat, m["notfound"])
		return nil
	}
	supa.Patch("orders", "code=eq."+code, map[string]any{"status": "processing", "requester_jid": chat.String()})
	reply(chat, m["preparing"])

	st := order.Sticker
	webp, ogg, secs, animated, err := ensureProcessed(&st)
	if err != nil {
		return err
	}
	if err := sendSoundSticker(cli, chat, webp, ogg, secs, animated); err != nil {
		return err
	}
	supa.Patch("orders", "code=eq."+code, map[string]any{"status": "sent", "sent_at": time.Now().UTC().Format(time.RFC3339)})
	supa.Patch("stickers", "id=eq."+st.ID, map[string]any{"sends": st.Sends + 1})
	last, _ := reply(chat, m["done"])
	deleteChatLater(chat, isSelfChat, last)
	return nil
}

// ensureProcessed genera (una sola vez) el WebP y el OGG, y los guarda en el bucket público.
// Imagen -> sticker estático + audio ≤10 s. Video -> sticker animado + audio ≤10 s.
// Los archivos van en "<id>/v3/": versiones anteriores (animadas o con metadatos) se regeneran.
// Sticker sin sonido (audio_path vacío, opción "Sin sonido" del editor): solo WebP, ogg = nil.
// stickerLocks: un procesado a la vez por sticker. El procesado anticipado (POST /process) y un envío
// pueden coincidir; sin esto, uno podría buscar los originales cuando el otro ya los borró.
var stickerLocks sync.Map

func lockSticker(id string) func() {
	m, _ := stickerLocks.LoadOrStore(id, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func ensureProcessed(st *Sticker) (webp, ogg []byte, secs uint32, animated bool, err error) {
	defer lockSticker(st.ID)()
	// datos frescos: otro proceso pudo haberlo procesado (y borrado los originales) mientras esperábamos
	if fresh, e := supa.GetSticker(st.ID); e == nil && fresh != nil {
		*st = *fresh
	}
	silent := st.AudioPath == ""
	if silent && st.WebpPath != nil && strings.HasPrefix(*st.WebpPath, st.ID+"/v3/") {
		if w, err1 := supa.Download("stickers", *st.WebpPath); err1 == nil {
			return w, nil, 0, strings.HasSuffix(*st.WebpPath, "anim.webp"), nil
		}
	}
	if !silent && st.WebpPath != nil && st.OggPath != nil && strings.HasPrefix(*st.WebpPath, st.ID+"/v3/") {
		w, err1 := supa.Download("stickers", *st.WebpPath)
		o, err2 := supa.Download("stickers", *st.OggPath)
		if err1 == nil && err2 == nil {
			dir, _ := os.MkdirTemp("", "stk")
			defer os.RemoveAll(dir)
			p := filepath.Join(dir, "a.ogg")
			os.WriteFile(p, o, 0o644)
			return w, o, durationSeconds(p), strings.HasSuffix(*st.WebpPath, "anim.webp"), nil
		}
	}
	dir, err := os.MkdirTemp("", "stk")
	if err != nil {
		return
	}
	defer os.RemoveAll(dir)
	img, err := supa.Download("uploads", st.ImagePath)
	if err != nil {
		return
	}
	imgFile := filepath.Join(dir, "in"+filepath.Ext(st.ImagePath))
	os.WriteFile(imgFile, img, 0o644)
	ct := http.DetectContentType(img)
	animated = strings.HasPrefix(ct, "video/") || strings.Contains(".mp4.mov.webm.m4v", strings.ToLower(filepath.Ext(st.ImagePath)))

	var edits videoEdits
	if animated {
		edits = fetchVideoEdits(st.ID, dir)
	}
	if webp, err = makeWebP(imgFile, animated, dir, edits); err != nil {
		return
	}
	kind := "static"
	if animated {
		kind = "anim"
	}
	wp, op, mp := st.ID+"/v3/sticker-"+kind+".webp", st.ID+"/v3/audio.ogg", st.ID+"/v3/audio.m4a"
	var m4a []byte
	if !silent {
		var aud []byte
		if aud, err = supa.Download("uploads", st.AudioPath); err != nil {
			return
		}
		audFile := filepath.Join(dir, "in_audio"+filepath.Ext(st.AudioPath))
		os.WriteFile(audFile, aud, 0o644)
		maxSecs := float64(maxAudioStatic)
		if animated {
			maxSecs = maxAudioAnimated
			if edits.Length > 0 {
				maxSecs = edits.Length // el audio no puede durar más que la animación (llegaría mudo)
			}
		}
		if ogg, secs, err = makeOgg(audFile, dir, maxSecs); err != nil {
			return
		}
		// AAC para la web y la app de iOS (Safari antiguo no reproduce OGG). Si falla, la web usa el OGG.
		if m, e := makeM4a(audFile, dir, maxSecs); e == nil {
			m4a = m
		} else {
			log.Warnf("m4a %s: %v", st.ID, e)
		}
	}
	if err = supa.Upload("stickers", wp, "image/webp", webp); err != nil {
		return
	}
	patch := map[string]any{"webp_path": wp}
	// miniatura de la galería (migración 018); si falla, la web usa el WebP completo
	if th, e := makeThumb(dir, animated); e != nil {
		log.Warnf("thumb %s: %v", st.ID, e)
	} else if tp := st.ID + "/v3/thumb.webp"; supa.Upload("stickers", tp, "image/webp", th) == nil {
		patch["thumb_path"] = tp
	}
	if !silent {
		if err = supa.Upload("stickers", op, "audio/ogg", ogg); err != nil {
			return
		}
		patch["ogg_path"] = op
		if m4a != nil && supa.Upload("stickers", mp, "audio/mp4", m4a) == nil {
			patch["m4a_path"] = mp
		}
	}
	if err = supa.Patch("stickers", "id=eq."+st.ID, patch); err != nil {
		return
	}
	// Ya están los archivos finales: los originales (videos de hasta 25 MB) no se vuelven a usar.
	originals := []string{st.ImagePath}
	if !silent {
		originals = append(originals, st.AudioPath)
	}
	if st.Overlay != nil && *st.Overlay != "" {
		originals = append(originals, *st.Overlay)
	}
	if st.Mask != nil && *st.Mask != "" {
		originals = append(originals, *st.Mask)
	}
	if e := supa.Remove("uploads", originals); e != nil {
		log.Warnf("borrando originales de %s: %v", st.ID, e)
	} else {
		supa.Patch("stickers", "id=eq."+st.ID, map[string]any{"originals_deleted_at": time.Now().UTC().Format(time.RFC3339)})
	}
	return webp, ogg, secs, animated, nil
}

// Sin audio (sticker "Sin sonido") se envía como sticker normal de WhatsApp.
func sendSoundSticker(c *whatsmeow.Client, to types.JID, rawWebp, audio []byte, secs uint32, animated bool) error {
	ctx := context.Background()
	exif := map[string]string{
		"sticker-pack-id": "wasap",
		// al tocar el sticker en WhatsApp se ve el paquete y el autor: ahí va la web
		"sticker-pack-name":      "wasap.site",
		"sticker-pack-publisher": "Hecho en wasap.site",
	}
	if len(audio) > 0 {
		sum := sha256.Sum256(audio)
		exif["sound-sha256"] = hex.EncodeToString(sum[:])
	}
	webp, err := addExif(rawWebp, exif)
	if err != nil {
		return err
	}
	up, err := c.Upload(ctx, webp, whatsmeow.MediaImage)
	if err != nil {
		return fmt.Errorf("subiendo sticker: %w", err)
	}
	now := time.Now()
	sticker := &waE2E.StickerMessage{
		URL: proto.String(up.URL), DirectPath: proto.String(up.DirectPath), MediaKey: up.MediaKey,
		FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: proto.Uint64(up.FileLength),
		Mimetype: proto.String("image/webp"), Width: proto.Uint32(512), Height: proto.Uint32(512),
		IsAnimated: proto.Bool(animated), IsLottie: proto.Bool(false), IsAvatar: proto.Bool(false), IsAiSticker: proto.Bool(false),
		MediaKeyTimestamp: proto.Int64(now.Unix()), StickerSentTS: proto.Int64(now.UnixMilli()),
	}
	if len(audio) == 0 {
		_, err = c.SendMessage(ctx, to, &waE2E.Message{StickerMessage: sticker})
		return err
	}
	ua, err := c.Upload(ctx, audio, whatsmeow.MediaAudio)
	if err != nil {
		return fmt.Errorf("subiendo audio: %w", err)
	}
	sticker.Audio = &waE2E.StickerMessage_AudioMessage{AudioMessage: &waE2E.AudioMessage{
		URL: proto.String(ua.URL), DirectPath: proto.String(ua.DirectPath), MediaKey: ua.MediaKey,
		FileEncSHA256: ua.FileEncSHA256, FileSHA256: ua.FileSHA256, FileLength: proto.Uint64(ua.FileLength),
		Mimetype: proto.String("audio/ogg; codecs=opus"), Seconds: proto.Uint32(secs),
		PTT: proto.Bool(false), MediaKeyTimestamp: proto.Int64(now.Unix()),
	}}
	msg := &waE2E.Message{AudioStickerMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{StickerMessage: sticker}}}
	_, err = c.SendMessage(ctx, to, msg)
	return err
}

func main() {
	loadEnv(".env")
	ctx := context.Background()
	lvl := os.Getenv("LOG")
	if lvl == "" {
		lvl = "INFO"
	}
	log = waLog.Stdout("BOT", lvl, true)
	supa = newSupa()
	if supa.URL == "" || supa.Key == "" {
		panic("faltan SUPABASE_URL / SUPABASE_SECRET_KEY")
	}
	if err := initLinks(ctx); err != nil {
		panic(fmt.Sprintf("no se pudo preparar la base de vinculaciones: %v", err))
	}
	go gcLinks()
	if dir := filepath.Dir(sessionPath()); os.Getenv("RAILWAY_ENVIRONMENT") != "" && os.Getenv("RAILWAY_VOLUME_MOUNT_PATH") == "" {
		log.Warnf("No hay un volumen de Railway: la sesión de WhatsApp se perderá en cada despliegue. Monta un volumen en %s", dir)
	}
	startHTTP()
	// Bot principal (número propio): se enciende/apaga desde /admin de la web (settings.bot_enabled).
	// Si nunca se tocó el interruptor, manda MAIN_BOT.
	if mainBotWanted() {
		if err := startMainBot(); err != nil {
			log.Errorf("no se pudo encender el bot principal: %v", err)
		}
	} else {
		log.Infof("Bot principal apagado: solo envíos con la cuenta del usuario (Envío Directo)")
	}
	waitSignal()
	mainBot.Lock()
	stopLocked()
	mainBot.Unlock()
}

func waitSignal() {
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM)
	<-c
}
