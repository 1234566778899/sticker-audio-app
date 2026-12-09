-- Miniatura liviana para la galería (2026-12-08): WebP de 192 px a 5 fps en <id>/v3/thumb.webp.
-- La genera el bot al procesar; los stickers anteriores se rellenaron con un script.
-- Pesa ~15–25 % del sticker completo: la galería es lo que más egress gasta en Supabase.
alter table public.stickers add column if not exists thumb_path text;
