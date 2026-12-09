package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Límites de audio de WhatsApp para stickers con sonido:
// sticker estático (imagen) y animado (video): hasta 10 s.
// (Antes el animado iba a 5 s porque con más llegaba mudo, pero la animación duraba 6 s;
// ahora la animación también dura hasta 10 s.)
const (
	maxAudioStatic   = 10
	maxAudioAnimated = 10
)

// makeWebP convierte una imagen en sticker WebP ESTÁTICO 512x512 (<100 KB) o un video
// en sticker ANIMADO (<500 KB, hasta 10 s a 10 fps). En video aplica los textos y el fragmento elegidos.
func makeWebP(input string, isVideo bool, workdir string, ed videoEdits) ([]byte, error) {
	if !isVideo {
		return makeStaticWebP(input, workdir)
	}
	frames := filepath.Join(workdir, "f")
	os.MkdirAll(frames, 0o755)
	fit := "scale=512:512:force_original_aspect_ratio=decrease,pad=512:512:(ow-iw)/2:(oh-ih)/2:color=0x00000000"
	args := []string{"-y", "-loglevel", "error"}
	if ed.Start > 0 {
		args = append(args, "-ss", fmt.Sprintf("%.2f", ed.Start)) // antes de -i: salta rápido al fragmento
	}
	args = append(args, "-i", input)
	// encuadre elegido: recorte cuadrado del video (fracciones) estirado a 512x512; sin él, el video entra completo
	geom := "format=rgba," + fit
	if c := ed.Crop; c != nil {
		geom = fmt.Sprintf("format=rgba,crop=iw*%.5f:ih*%.5f:iw*%.5f:ih*%.5f,scale=512:512", c[2], c[3], c[0], c[1])
	}
	graph := "[0:v]fps=10," + geom + "[v0]"
	last, n := "[v0]", 1
	if ed.Mask != "" && ed.Crop != nil {
		// forma (círculo, corazón…): la máscara en blanco y negro pasa a ser la transparencia del cuadro
		args = append(args, "-i", ed.Mask)
		graph += fmt.Sprintf(";[%d:v]scale=512:512,format=gray[m];%s[m]alphamerge[v1]", n, last)
		last, n = "[v1]", n+1
	}
	if ed.Overlay != "" {
		// capa de textos y borde (PNG 512x512, mismas coordenadas que el sticker) encima de cada cuadro
		args = append(args, "-i", ed.Overlay)
		graph += fmt.Sprintf(";[%d:v]scale=512:512,format=rgba[o];%s[o]overlay=0:0:format=auto[v2]", n, last)
		last = "[v2]"
	}
	graph += ";" + last + "format=rgba"
	length := float64(maxAudioAnimated)
	if ed.Length > 0 {
		length = ed.Length // fragmento más corto elegido en el recortador
	}
	args = append(args, "-t", fmt.Sprintf("%.2f", length), "-filter_complex", graph)
	args = append(args, filepath.Join(frames, "%03d.png"))
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("ffmpeg frames: %v %s", err, out)
	}
	list, _ := filepath.Glob(filepath.Join(frames, "*.png"))
	if len(list) == 0 {
		return nil, fmt.Errorf("no se generaron cuadros")
	}
	out := filepath.Join(workdir, "sticker.webp")
	encode := func(frames []string, delay, q string) error {
		a := []string{"-loop", "0", "-lossy", "-q", q, "-m", "4", "-d", delay}
		a = append(a, frames...)
		a = append(a, "-o", out)
		if o, err := exec.Command("img2webp", a...).CombinedOutput(); err != nil {
			return fmt.Errorf("img2webp: %v %s", err, o)
		}
		return nil
	}
	// WhatsApp acepta hasta 500 KB, pero se apunta a 300 KB para ahorrar almacenamiento (antes el promedio era 344 KB)
	small := func() bool { st, _ := os.Stat(out); return st != nil && st.Size() < 300_000 }
	for _, q := range []string{"65", "50", "35", "20", "10"} { // baja calidad hasta que pese < 300 KB
		if err := encode(list, "100", q); err != nil {
			return nil, err
		}
		if small() {
			return os.ReadFile(out)
		}
	}
	// video muy cargado: la mitad de los cuadros (5 fps), misma duración
	half := make([]string, 0, len(list)/2+1)
	for i := 0; i < len(list); i += 2 {
		half = append(half, list[i])
	}
	for _, q := range []string{"35", "20", "10"} {
		if err := encode(half, "200", q); err != nil {
			return nil, err
		}
		if small() {
			break
		}
	}
	return os.ReadFile(out)
}

// makeStaticWebP: una sola imagen 512x512 con transparencia, WebP con cabecera VP8X (<100 KB).
func makeStaticWebP(input, workdir string) ([]byte, error) {
	png := filepath.Join(workdir, "frame.png")
	fit := "format=rgba,scale=512:512:force_original_aspect_ratio=decrease,pad=512:512:(ow-iw)/2:(oh-ih)/2:color=0x00000000"
	if o, err := exec.Command("ffmpeg", "-y", "-loglevel", "error", "-i", input, "-frames:v", "1", "-vf", fit, png).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("ffmpeg imagen: %v %s", err, o)
	}
	out := filepath.Join(workdir, "sticker.webp")
	for _, q := range []string{"80", "65", "50", "35", "20"} { // baja calidad hasta que pese < 100 KB
		if o, err := exec.Command("cwebp", "-quiet", "-q", q, "-alpha_q", "90", "-m", "6", "-exact", png, "-o", out).CombinedOutput(); err != nil {
			return nil, fmt.Errorf("cwebp: %v %s", err, o)
		}
		if st, _ := os.Stat(out); st != nil && st.Size() < 98_000 {
			break
		}
	}
	return os.ReadFile(out)
}

// makeThumb: miniatura liviana para la galería de la web (192 px, ≤5 fps, calidad baja; ~15–25 % del
// sticker). Usa lo que dejó makeWebP en workdir: los cuadros PNG del animado ("f/") o "frame.png" del estático.
// La galería mostraba el WebP completo (~256 KB) en tarjetas de ~150 px y era lo que más egress gastaba.
func makeThumb(workdir string, animated bool) ([]byte, error) {
	out := filepath.Join(workdir, "thumb.webp")
	if !animated {
		if o, err := exec.Command("cwebp", "-quiet", "-q", "60", "-alpha_q", "80", "-m", "6", "-resize", "192", "192",
			filepath.Join(workdir, "frame.png"), "-o", out).CombinedOutput(); err != nil {
			return nil, fmt.Errorf("cwebp thumb: %v %s", err, o)
		}
		return os.ReadFile(out)
	}
	small := filepath.Join(workdir, "t")
	os.MkdirAll(small, 0o755)
	// los cuadros salen a 10 fps: fps=5 se queda con uno de cada dos (misma duración)
	if o, err := exec.Command("ffmpeg", "-y", "-loglevel", "error", "-framerate", "10", "-i", filepath.Join(workdir, "f", "%03d.png"),
		"-vf", "fps=5,scale=192:192:flags=lanczos", filepath.Join(small, "%03d.png")).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("ffmpeg thumb: %v %s", err, o)
	}
	list, _ := filepath.Glob(filepath.Join(small, "*.png"))
	if len(list) == 0 {
		return nil, fmt.Errorf("thumb sin cuadros")
	}
	a := []string{"-loop", "0", "-lossy", "-q", "20", "-m", "4", "-d", "200"}
	a = append(a, list...)
	a = append(a, "-o", out)
	if o, err := exec.Command("img2webp", a...).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("img2webp thumb: %v %s", err, o)
	}
	return os.ReadFile(out)
}

// makeM4a: el mismo audio en AAC mono (~50 KB por 10 s) para reproducirlo en la web y en iOS.
func makeM4a(input, workdir string, maxSecs float64) ([]byte, error) {
	out := filepath.Join(workdir, "audio.m4a")
	if o, err := exec.Command("ffmpeg", "-y", "-loglevel", "error", "-i", input, "-vn",
		"-map_metadata", "-1", "-map_chapters", "-1", "-t", fmt.Sprintf("%.2f", maxSecs),
		"-af", "loudnorm=I=-16:TP=-1.5", "-c:a", "aac", "-b:a", "48k", "-ac", "1", "-ar", "44100",
		"-movflags", "+faststart", out).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("ffmpeg m4a: %v %s", err, o)
	}
	return os.ReadFile(out)
}

// makeOgg recorta a maxSecs y convierte a OGG Opus mono 48 kHz (formato de nota de voz de WhatsApp).
func makeOgg(input, workdir string, maxSecs float64) ([]byte, uint32, error) {
	out := filepath.Join(workdir, "audio.ogg")
	if o, err := exec.Command("ffmpeg", "-y", "-loglevel", "error", "-i", input, "-vn",
		// sin metadatos: los MP3 de editores como CapCut traen etiquetas enormes que,
		// copiadas al OGG, hacen que WhatsApp no reproduzca el sonido del sticker
		"-map_metadata", "-1", "-map_chapters", "-1", "-fflags", "+bitexact",
		"-t", fmt.Sprintf("%.2f", maxSecs),
		"-af", "loudnorm=I=-16:TP=-1.5", "-c:a", "libopus", "-b:a", "48k", "-ac", "1", "-ar", "48000", out).CombinedOutput(); err != nil {
		return nil, 0, fmt.Errorf("ffmpeg audio: %v %s", err, o)
	}
	b, err := os.ReadFile(out)
	return b, durationSeconds(out), err
}

func durationSeconds(path string) uint32 {
	o, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "format=duration", "-of", "csv=p=0", path).Output()
	if err != nil {
		return 5
	}
	f, _ := strconv.ParseFloat(strings.TrimSpace(string(o)), 64)
	if f < 1 {
		return 1
	}
	return uint32(f + 0.5)
}

// ---------- EXIF del sticker (incluye "sound-sha256") ----------

func addExif(webp []byte, meta map[string]string) ([]byte, error) {
	if len(webp) < 12 || string(webp[0:4]) != "RIFF" || string(webp[8:12]) != "WEBP" {
		return nil, fmt.Errorf("no es un WebP")
	}
	type chunk struct {
		cc   string
		data []byte
	}
	var chunks []chunk
	for o := 12; o+8 <= len(webp); {
		cc := string(webp[o : o+4])
		size := int(binary.LittleEndian.Uint32(webp[o+4:]))
		if o+8+size > len(webp) {
			return nil, fmt.Errorf("WebP corrupto")
		}
		if cc != "EXIF" {
			chunks = append(chunks, chunk{cc, append([]byte(nil), webp[o+8:o+8+size]...)})
		}
		o += 8 + size + size%2
	}
	if len(chunks) == 0 {
		return nil, fmt.Errorf("WebP vacío")
	}
	if chunks[0].cc != "VP8X" {
		// WebP simple (VP8/VP8L): se crea la cabecera extendida para poder llevar EXIF
		w, h := 512, 512
		vp8x := make([]byte, 10)
		vp8x[4], vp8x[5], vp8x[6] = byte((w-1)&0xff), byte((w-1)>>8), 0
		vp8x[7], vp8x[8], vp8x[9] = byte((h-1)&0xff), byte((h-1)>>8), 0
		if chunks[0].cc == "VP8L" {
			vp8x[0] |= 0x10 // VP8L puede llevar alfa
		}
		chunks = append([]chunk{{"VP8X", vp8x}}, chunks...)
	}
	chunks[0].data[0] |= 0x20
	payload, _ := json.Marshal(meta)
	exif := make([]byte, 26+len(payload))
	copy(exif, "II")
	binary.LittleEndian.PutUint16(exif[2:], 0x2a)
	binary.LittleEndian.PutUint32(exif[4:], 8)
	binary.LittleEndian.PutUint16(exif[8:], 1)
	binary.LittleEndian.PutUint16(exif[10:], 0x5741)
	binary.LittleEndian.PutUint16(exif[12:], 7)
	binary.LittleEndian.PutUint32(exif[14:], uint32(len(payload)))
	binary.LittleEndian.PutUint32(exif[18:], 26)
	copy(exif[26:], payload)
	chunks = append(chunks, chunk{"EXIF", exif})

	var body []byte
	for _, c := range chunks {
		h := make([]byte, 8)
		copy(h, c.cc)
		binary.LittleEndian.PutUint32(h[4:], uint32(len(c.data)))
		body = append(body, h...)
		body = append(body, c.data...)
		if len(c.data)%2 == 1 {
			body = append(body, 0)
		}
	}
	out := make([]byte, 12, 12+len(body))
	copy(out, "RIFF")
	binary.LittleEndian.PutUint32(out[4:], uint32(4+len(body)))
	copy(out[8:], "WEBP")
	return append(out, body...), nil
}
