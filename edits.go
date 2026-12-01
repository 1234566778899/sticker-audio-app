package main

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
)

// videoEdits: lo que la persona eligió en el editor para un sticker de video.
// overlay = capa PNG 512x512 con los textos (se pega en cada cuadro); start = segundo desde el que
// empieza el fragmento de 10 s. Si las columnas no existen aún (migración 008) o falla, va sin cambios.
type videoEdits struct {
	Overlay string  // ruta local del PNG ("" = sin textos)
	Start   float64 // segundos
}

func fetchVideoEdits(stickerID, dir string) videoEdits {
	var ed videoEdits
	b, err := supa.do("GET", "/rest/v1/stickers?select=overlay_path,video_start&id=eq."+url.QueryEscape(stickerID), nil, nil)
	if err != nil {
		return ed
	}
	var rows []struct {
		OverlayPath *string  `json:"overlay_path"`
		VideoStart  *float64 `json:"video_start"`
	}
	if json.Unmarshal(b, &rows) != nil || len(rows) == 0 {
		return ed
	}
	if v := rows[0].VideoStart; v != nil && *v > 0 && *v < 600 {
		ed.Start = *v
	}
	if p := rows[0].OverlayPath; p != nil && *p != "" {
		if png, err := supa.Download("uploads", *p); err == nil {
			f := filepath.Join(dir, "overlay.png")
			if os.WriteFile(f, png, 0o644) == nil {
				ed.Overlay = f
			}
		}
	}
	return ed
}
