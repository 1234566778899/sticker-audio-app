package main

import (
	"regexp"
	"strings"
	"sync"
)

// Procesado anticipado: la web avisa apenas se crea un sticker (POST /process/{id}) y el bot genera
// el WebP + OGG en segundo plano. Así la galería muestra el WebP liviano (CDN) en vez del archivo
// original (videos de varios MB) aunque nadie lo haya recibido todavía. Al terminar, ensureProcessed
// borra los originales de "uploads" (así el almacenamiento solo guarda los archivos finales).
var (
	uuidRe     = regexp.MustCompile(`^[0-9a-f-]{36}$`)
	processSem = make(chan struct{}, 2) // ffmpeg es pesado: pocos a la vez, para no frenar los envíos
	processing sync.Map
)

func processLater(id string) {
	if _, busy := processing.LoadOrStore(id, true); busy {
		return
	}
	go func() {
		defer processing.Delete(id)
		processSem <- struct{}{}
		defer func() { <-processSem }()
		st, err := supa.GetSticker(id)
		if err != nil || st == nil {
			return
		}
		if st.WebpPath != nil && strings.HasPrefix(*st.WebpPath, st.ID+"/v3/") && (st.AudioPath == "" || st.OggPath != nil) {
			return // ya procesado
		}
		if _, _, _, _, err := ensureProcessed(st); err != nil {
			log.Warnf("procesando %s: %v", id, err)
		}
	}()
}
