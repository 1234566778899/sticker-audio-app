-- Forma elegida para el video (2026-12-02): la página del sticker la usa para mostrar el video con su encuadre
-- mientras el bot todavía no genera el WebP (después ya viene aplicado en el sticker).
alter table stickers add column if not exists video_shape text;
