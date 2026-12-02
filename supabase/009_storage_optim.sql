-- Optimización de almacenamiento (2026-12-02, proyecto nuevo tras pasar la cuota del plan gratis con 10 GB de originales).
-- El bot procesa cada sticker al crearlo y borra los originales del bucket "uploads"; solo quedan los finales en "stickers".

-- m4a_path: audio AAC liviano (bucket "stickers") para reproducir en la web y en iOS (Safari antiguo no lee OGG).
-- originals_deleted_at: cuándo se borraron los originales (image_path/audio_path/overlay_path ya no existen en Storage).
alter table stickers add column if not exists m4a_path text;
alter table stickers add column if not exists originals_deleted_at timestamptz;

-- Archivos de "uploads" que nadie usa (subidos y abandonados antes de crear el sticker).
create or replace function public.orphan_uploads(min_age interval default '24 hours', max_rows int default 1000)
returns setof text language sql stable security definer set search_path = public, storage as $$
  select o.name from storage.objects o
  where o.bucket_id = 'uploads' and o.created_at < now() - min_age
    and not exists (
      select 1 from public.stickers s
      where o.name = s.image_path or o.name = s.audio_path or o.name = s.overlay_path
    )
  limit max_rows;
$$;

-- Stickers privados que nunca se enviaron (ni se pidieron con éxito) y ya son viejos.
create or replace function public.stale_stickers(min_age interval default '30 days', max_rows int default 500)
returns setof uuid language sql stable security definer set search_path = public as $$
  select s.id from public.stickers s
  where not s.is_public and s.created_at < now() - min_age
    and not exists (select 1 from public.orders o where o.sticker_id = s.id and o.status = 'sent')
  order by s.created_at
  limit max_rows;
$$;

revoke all on function public.orphan_uploads(interval, int) from public, anon, authenticated;
revoke all on function public.stale_stickers(interval, int) from public, anon, authenticated;
grant execute on function public.orphan_uploads(interval, int) to service_role;
grant execute on function public.stale_stickers(interval, int) to service_role;
