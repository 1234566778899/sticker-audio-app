-- Editor tipo Sticker Maker (2026-12-01): textos sobre el video y elegir qué fragmento se usa.
-- overlay_path: capa PNG transparente de 512x512 con los textos (bucket "uploads"); el bot la pega en cada cuadro.
-- video_start: segundo del video desde el que empieza el fragmento de 10 s (0 = desde el inicio).
-- Solo agrega columnas opcionales: no cambia ni borra datos existentes.
alter table public.stickers
  add column if not exists overlay_path text,
  add column if not exists video_start real not null default 0;
