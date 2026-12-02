-- Encuadre de videos (2026-12-02): el usuario elige forma (cuadrado, redondeado, círculo, corazón, estrella)
-- y qué parte del video se ve. Sin estos datos el video entra completo, como antes.
-- video_crop: "x,y,w,h" en fracciones del video (recorte cuadrado en píxeles); mask_path: PNG 512x512 en blanco
-- y negro con la forma (bucket "uploads", se borra con los demás originales al procesar).
alter table stickers add column if not exists video_crop text;
alter table stickers add column if not exists mask_path text;

create or replace function public.orphan_uploads(min_age interval default '24 hours', max_rows int default 1000)
returns setof text language sql stable security definer set search_path = public, storage as $$
  select o.name from storage.objects o
  where o.bucket_id = 'uploads' and o.created_at < now() - min_age
    and not exists (
      select 1 from public.stickers s
      where o.name = s.image_path or o.name = s.audio_path or o.name = s.overlay_path or o.name = s.mask_path
    )
  limit max_rows;
$$;
revoke all on function public.orphan_uploads(interval, int) from public, anon, authenticated;
grant execute on function public.orphan_uploads(interval, int) to service_role;
