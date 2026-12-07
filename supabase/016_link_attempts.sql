-- Resultado de cada intento de Envío Directo, para medir por país si la vinculación funciona.
-- Nunca se guarda el número: solo el país (del número, o de la IP en modo QR) y un detalle de su forma
-- (p. ej. Brasil: código de área y si trae el 9). Lo escribe el bot al cerrar la sesión temporal.
create table if not exists public.link_attempts (
  id          bigserial primary key,
  order_code  text,
  mode        text not null check (mode in ('phone','qr')),
  platform    text not null default 'web' check (platform in ('web','ios','android')),
  country     text,                 -- ISO de 2 letras
  detail      text,                 -- forma del número, sin el número
  linked      boolean not null default false,  -- el usuario llegó a vincular su WhatsApp
  status      text not null,        -- sent | failed | expired | cancelled
  error       text,
  seconds     integer,              -- duración de la sesión
  created_at  timestamptz not null default now()
);
create index if not exists link_attempts_created_idx on public.link_attempts (created_at desc);

alter table public.link_attempts enable row level security;
grant select, insert, update, delete on public.link_attempts to service_role;
grant usage, select on sequence public.link_attempts_id_seq to service_role;
revoke all on public.link_attempts from anon, authenticated;
