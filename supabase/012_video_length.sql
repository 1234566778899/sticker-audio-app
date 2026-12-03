-- Duración del fragmento del video (2026-12-03): la persona puede elegir menos de 10 s en el recortador.
-- null = 10 s (lo de siempre, también para la app de iOS 1.3). El bot corta la animación y el audio a esta duración.
alter table stickers add column if not exists video_length real;
