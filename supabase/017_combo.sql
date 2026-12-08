-- Pase Combo (2026-12-08): por US$ 0,99 / S/ 3,90 durante 7 días se juntan varios stickers
-- y se reciben todos con una sola vinculación del Envío Directo.
alter table plans add column if not exists combo_until timestamptz;
alter table payments add column if not exists product text not null default 'plan';
