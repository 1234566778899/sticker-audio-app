package main

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// videoEdits: lo que la persona eligió en el editor para un sticker de video.
// overlay = capa PNG 512x512 con los textos (se pega en cada cuadro); start = segundo desde el que
// empieza el fragmento de 10 s. Si las columnas no existen aún (migración 008) o falla, va sin cambios.
// crop = encuadre elegido (fracciones del video: x, y, ancho, alto; cuadrado en píxeles) y mask = PNG 512x512
// en blanco y negro con la forma (círculo, corazón…; blanco = se ve). Sin crop, el video entra completo.
type videoEdits struct {
	Overlay string      // ruta local del PNG ("" = sin textos)
	Start   float64     // segundos
	Length  float64     // duración del fragmento en segundos (0 = 10 s)
	Crop    *[4]float64 // nil = video completo (con espacios transparentes)
	Mask    string      // ruta local del PNG de la forma ("" = cuadrado completo)
}

// parseCrop lee "x,y,w,h" (fracciones 0–1) y descarta valores fuera de rango.
func parseCrop(s string) *[4]float64 {
	parts := strings.Split(s, ",")
	if len(parts) != 4 {
		return nil
	}
	var c [4]float64
	for i, p := range parts {
		v, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil || v < 0 || v > 1 {
			return nil
		}
		c[i] = v
	}
	if c[2] < 0.02 || c[3] < 0.02 || c[0]+c[2] > 1.001 || c[1]+c[3] > 1.001 {
		return nil
	}
	return &c
}

func fetchVideoEdits(stickerID, dir string) videoEdits {
	var ed videoEdits
	b, err := supa.do("GET", "/rest/v1/stickers?select=overlay_path,video_start,video_length,video_crop,mask_path&id=eq."+url.QueryEscape(stickerID), nil, nil)
	if err != nil {
		return ed
	}
	var rows []struct {
		OverlayPath *string  `json:"overlay_path"`
		VideoStart  *float64 `json:"video_start"`
		VideoLength *float64 `json:"video_length"`
		VideoCrop   *string  `json:"video_crop"`
		MaskPath    *string  `json:"mask_path"`
	}
	if json.Unmarshal(b, &rows) != nil || len(rows) == 0 {
		return ed
	}
	if v := rows[0].VideoStart; v != nil && *v > 0 && *v < 600 {
		ed.Start = *v
	}
	if v := rows[0].VideoLength; v != nil && *v >= 0.5 && *v < maxAudioAnimated {
		ed.Length = *v
	}
	if c := rows[0].VideoCrop; c != nil && *c != "" {
		ed.Crop = parseCrop(*c)
	}
	if p := rows[0].MaskPath; p != nil && *p != "" && ed.Crop != nil {
		if png, err := supa.Download("uploads", *p); err == nil {
			f := filepath.Join(dir, "mask.png")
			if os.WriteFile(f, png, 0o644) == nil {
				ed.Mask = f
			}
		}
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
