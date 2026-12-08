package main

// Envío con la cuenta del propio usuario ("Enviármelo con mi WhatsApp").
//
// En vez de que el número del bot mande el sticker, el usuario vincula SU WhatsApp
// por unos segundos (código de 8 letras en el celular o QR en la computadora),
// el bot se envía el sticker a su propio chat ("Tú") y cierra la sesión enseguida:
// el dispositivo desaparece de "Dispositivos vinculados" y no queda nada guardado.
//
// Reglas de privacidad:
//   - no se descarga el historial de chats (ManualHistorySyncDownload) ni se leen mensajes;
//   - la sesión vive en una base SQLite temporal que se borra al arrancar y al terminar;
//   - máximo linkTimeout por sesión; al terminar siempre Logout + borrar el dispositivo.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/skip2/go-qrcode"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

const (
	linkTimeout   = 3 * time.Minute
	maxLinks      = 15 // sesiones temporales a la vez
	linkKeepAfter = 10 * time.Minute
	maxCombo      = 30 // Pase Combo: stickers por vinculación
)

// Estados que ve la web: waiting (mostrar código/QR) → linked → sending → sent | failed | expired
type linkSession struct {
	ID        string    `json:"id"`
	Code      string    `json:"-"` // STK-…
	Mode      string    `json:"mode"`
	Status    string    `json:"status"`
	PairCode  string    `json:"pairCode,omitempty"`
	QR        string    `json:"qr,omitempty"` // data:image/png;base64,…
	Error     string    `json:"error,omitempty"`
	Closed    bool      `json:"closed"`   // ya se cerró la sesión temporal (siempre al final)
	LogoutOK  bool      `json:"logoutOk"` // WhatsApp confirmó el cierre: el dispositivo ya no está vinculado
	Total     int       `json:"total"`    // stickers a enviar en esta sesión (1, o varios con el Pase Combo)
	Done      int       `json:"done"`     // ya enviados
	CreatedAt time.Time `json:"-"`
	meta      linkMeta
	cancel    context.CancelFunc
}

// linkMeta: país, forma del número (sin el número) y plataforma, para medir la vinculación por país.
type linkMeta struct {
	Platform string `json:"platform"`
	Country  string `json:"country"`
	Detail   string `json:"detail"`
}

// recordAttempt guarda el resultado del intento en link_attempts (nunca el número).
func recordAttempt(s *linkSession, linked bool) {
	links.Lock()
	m, status, errMsg, mode, code, start := s.meta, s.Status, s.Error, s.Mode, s.Code, s.CreatedAt
	links.Unlock()
	platform := m.Platform
	if platform != "ios" && platform != "android" {
		platform = "web"
	}
	clip := func(v string, n int) string {
		if len(v) > n {
			return v[:n]
		}
		return v
	}
	row := map[string]any{
		"order_code": code, "mode": mode, "platform": platform,
		"country": clip(m.Country, 2), "detail": clip(m.Detail, 40),
		"linked": linked, "status": status, "error": clip(errMsg, 200),
		"seconds": int(time.Since(start).Seconds()),
	}
	body, _ := json.Marshal(row)
	if _, err := supa.do("POST", "/rest/v1/link_attempts", bytes.NewReader(body),
		map[string]string{"Content-Type": "application/json", "Prefer": "return=minimal"}); err != nil {
		log.Warnf("link %s: guardar intento: %v", code, err)
	}
}

var (
	linkStore *sqlstore.Container
	links     = struct {
		sync.Mutex
		m      map[string]*linkSession
		byCode map[string]string
	}{m: map[string]*linkSession{}, byCode: map[string]string{}}
	stkRe = regexp.MustCompile(`^STK-[A-Z0-9]{4,8}$`)
)

// initLinks prepara la base temporal de las sesiones (se borra en cada arranque).
func initLinks(ctx context.Context) error {
	store.SetOSInfo("wasap", [3]uint32{1, 0, 0})
	store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_CHROME.Enum()
	store.DeviceProps.RequireFullSync = proto.Bool(false)
	path := filepath.Join(os.TempDir(), "tuki-links.db")
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		os.Remove(p)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return err
	}
	linkStore = sqlstore.NewWithDB(db, "sqlite3", waLog.Stdout("LINKDB", "WARN", true))
	return linkStore.Upgrade(ctx)
}

func (s *linkSession) set(f func(*linkSession)) {
	links.Lock()
	f(s)
	links.Unlock()
}

func newLinkID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func qrDataURL(code string) string {
	png, err := qrcode.Encode(code, qrcode.Medium, 320)
	if err != nil {
		return ""
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
}

// startLink crea la sesión temporal y arranca la vinculación en segundo plano.
func startLink(code, mode, phone, lang string, meta linkMeta, extra []string) (*linkSession, error) {
	order, err := supa.GetOrder(code)
	if err != nil {
		return nil, err
	}
	if order == nil {
		return nil, errNotFound
	}
	// Pase Combo: los demás pedidos se envían en la misma sesión (la web ya validó el pase)
	orders := []*Order{order}
	for _, c := range extra {
		if len(orders) >= maxCombo {
			break
		}
		if o, err := supa.GetOrder(c); err == nil && o != nil {
			orders = append(orders, o)
		}
	}
	links.Lock()
	if id, ok := links.byCode[code]; ok {
		if s := links.m[id]; s != nil && (s.Status == "waiting" || s.Status == "linked" || s.Status == "sending") {
			links.Unlock()
			return nil, errBusy
		}
	}
	active := 0
	for _, s := range links.m {
		if s.Status == "waiting" || s.Status == "linked" || s.Status == "sending" {
			active++
		}
	}
	if active >= maxLinks {
		links.Unlock()
		return nil, errFull
	}
	s := &linkSession{ID: newLinkID(), Code: code, Mode: mode, Status: "waiting", CreatedAt: time.Now(), meta: meta, Total: len(orders)}
	links.m[s.ID] = s
	links.byCode[code] = s.ID
	links.Unlock()

	ready := make(chan error, 1)
	go runLink(s, orders, phone, lang, ready)
	// esperamos el primer código/QR para devolverlo de inmediato
	select {
	case err := <-ready:
		if err != nil {
			return nil, err
		}
	case <-time.After(20 * time.Second):
		return nil, errors.New("timeout preparando la vinculación")
	}
	return s, nil
}

var (
	errNotFound = errors.New("not_found")
	errBusy     = errors.New("busy")
	errFull     = errors.New("full")
	// WhatsApp limitó los pedidos de código de vinculación para ese número
	errRateLimited = errors.New("rate_limited")
)

func runLink(s *linkSession, orders []*Order, phone, lang string, ready chan<- error) {
	ctx, cancel := context.WithTimeout(context.Background(), linkTimeout)
	defer cancel()
	s.set(func(s *linkSession) { s.cancel = cancel }) // DELETE /link/{id} ("Generar otro código")
	device := linkStore.NewDevice()
	c := whatsmeow.NewClient(device, waLog.Stdout("LINK", "WARN", true))
	c.ManualHistorySyncDownload = true // nunca bajamos el historial de chats del usuario
	c.EnableAutoReconnect = true

	connected := make(chan struct{}, 1)
	loggedOut := make(chan struct{}, 1)
	c.AddEventHandler(func(e any) {
		switch v := e.(type) {
		case *events.PairSuccess:
			s.set(func(s *linkSession) { s.Status, s.PairCode, s.QR = "linked", "", "" })
			log.Infof("link %s: vinculado", s.Code)
		case *events.PairError:
			log.Warnf("link %s: error de vinculación: %v", s.Code, v.Error)
		case *events.Connected:
			if c.Store.ID != nil {
				select {
				case connected <- struct{}{}:
				default:
				}
			}
		case *events.LoggedOut:
			select {
			case loggedOut <- struct{}{}:
			default:
			}
		}
	})

	finish := func(status, msg string) {
		s.set(func(s *linkSession) {
			s.Status, s.PairCode, s.QR = status, "", ""
			if msg != "" {
				s.Error = msg
			}
		})
	}
	// pase lo que pase: cerrar sesión en el teléfono del usuario y borrar todo
	defer func() {
		lctx, lcancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer lcancel()
		recordAttempt(s, c.Store.ID != nil)
		logoutOK := c.Store.ID == nil // si nunca se vinculó, no hay nada que cerrar
		if c.Store.ID != nil {
			if err := c.Logout(lctx); err != nil {
				log.Warnf("link %s: logout: %v", s.Code, err)
			} else {
				logoutOK = true
			}
		}
		defer s.set(func(s *linkSession) { s.Closed, s.LogoutOK = true, logoutOK })
		c.Disconnect()
		if err := linkStore.DeleteDevice(lctx, device); err != nil && c.Store.ID != nil {
			log.Warnf("link %s: borrar dispositivo: %v", s.Code, err)
		}
	}()

	qrChan, err := c.GetQRChannel(ctx)
	if err != nil {
		ready <- err
		finish("failed", "qr")
		return
	}
	if err := c.Connect(); err != nil {
		ready <- err
		finish("failed", "connect")
		return
	}

	sentReady := false
	signalReady := func(err error) {
		if !sentReady {
			sentReady = true
			ready <- err
		}
	}

	for {
		select {
		case <-ctx.Done():
			signalReady(errors.New("timeout"))
			links.Lock()
			cancelled := s.Status == "cancelled"
			links.Unlock()
			if !cancelled {
				finish("expired", "")
			}
			return
		case <-loggedOut:
			signalReady(errors.New("logged out"))
			finish("failed", "logged_out")
			return
		case evt, ok := <-qrChan:
			if !ok {
				qrChan = nil // canal cerrado: ya se vinculó o se acabaron los códigos
				continue
			}
			switch evt.Event {
			case "code":
				if s.Mode == "phone" {
					if s.PairCode == "" {
						pc, err := c.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, "Chrome (Linux)")
						if err != nil {
							// 429 rate-overlimit: WhatsApp no da más códigos para ese número por un rato
							// (suele pasar tras pedir varios). Se distingue para avisar "espera" y no "número inválido".
							if errors.Is(err, whatsmeow.ErrIQRateOverLimit) || strings.Contains(err.Error(), "rate-overlimit") {
								signalReady(fmt.Errorf("%w: %v", errRateLimited, err))
								finish("failed", "rate_limited")
							} else {
								signalReady(err)
								finish("failed", "pair_phone")
							}
							return
						}
						s.set(func(s *linkSession) { s.PairCode = pc })
						signalReady(nil)
					}
				} else {
					s.set(func(s *linkSession) { s.QR = qrDataURL(evt.Code) })
					signalReady(nil)
				}
			case "success":
				// esperamos *events.Connected
			case "timeout":
				signalReady(errors.New("timeout"))
				finish("expired", "")
				return
			default:
				if evt.Error != nil {
					signalReady(evt.Error)
					finish("failed", evt.Event)
					return
				}
			}
		case <-connected:
			s.set(func(s *linkSession) { s.Status = "sending" })
			// pequeña pausa: recién vinculado, WhatsApp aún reparte las llaves del dispositivo nuevo
			time.Sleep(2 * time.Second)
			// el envío tiene su propio límite: con el Pase Combo pueden ser 30 stickers
			sendCtx, sendCancel := context.WithTimeout(context.Background(), 4*time.Minute)
			defer sendCancel()
			sent := 0
			for i, order := range orders {
				if sendCtx.Err() != nil {
					break
				}
				if i > 0 {
					time.Sleep(1500 * time.Millisecond) // sin ráfagas, aunque sea al chat propio
				}
				if err := sendToSelf(sendCtx, c, order); err != nil {
					log.Errorf("link %s (%s): %v", s.Code, order.Code, err)
					supa.Patch("orders", "code=eq."+order.Code, map[string]any{"status": "failed", "error": err.Error()})
					continue
				}
				sent++
				s.set(func(s *linkSession) { s.Done = sent })
			}
			if sent == 0 {
				finish("failed", "send")
				return
			}
			m := msgs[lang]
			if m == nil {
				m = msgs["es"]
			}
			c.SendMessage(sendCtx, c.Store.ID.ToNonAD(), &waE2E.Message{Conversation: proto.String(m["selfDone"])})
			time.Sleep(3 * time.Second) // que termine de salir antes de cerrar la sesión
			finish("sent", "")
			log.Infof("link %s: %d/%d stickers enviados y sesión cerrada", s.Code, sent, len(orders))
			return
		}
	}
}

// sendToSelf manda un sticker al chat propio del usuario vinculado (el texto final va una sola vez).
func sendToSelf(ctx context.Context, c *whatsmeow.Client, order *Order) error {
	supa.Patch("orders", "code=eq."+order.Code, map[string]any{"status": "processing", "requester_jid": "self"}) // no guardamos el número del usuario
	st := order.Sticker
	webp, ogg, secs, animated, err := ensureProcessed(&st)
	if err != nil {
		return err
	}
	if err := sendSoundSticker(c, c.Store.ID.ToNonAD(), webp, ogg, secs, animated); err != nil {
		return err
	}
	supa.Patch("orders", "code=eq."+order.Code, map[string]any{"status": "sent", "sent_at": time.Now().UTC().Format(time.RFC3339)})
	supa.Patch("stickers", "id=eq."+st.ID, map[string]any{"sends": st.Sends + 1})
	return nil
}

// limpieza de sesiones viejas en memoria
func gcLinks() {
	for range time.Tick(time.Minute) {
		links.Lock()
		for id, s := range links.m {
			if time.Since(s.CreatedAt) > linkKeepAfter {
				delete(links.m, id)
				if links.byCode[s.Code] == id {
					delete(links.byCode, s.Code)
				}
			}
		}
		links.Unlock()
	}
}

// API para la web (servidor a servidor, con LINK_API_KEY):
//
//	POST /link            {code, codes?, mode: "phone"|"qr", phone?, lang?} -> linkSession (codes: Pase Combo)
//	GET  /link/{id}       -> linkSession
func registerLinkRoutes(mux *http.ServeMux) {
	key := os.Getenv("LINK_API_KEY")
	auth := func(w http.ResponseWriter, r *http.Request) bool {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if key == "" || subtle.ConstantTimeCompare([]byte(got), []byte(key)) != 1 {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return false
		}
		return true
	}
	writeJSON := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("POST /link", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		var body struct {
			Code, Mode, Phone, Lang string
			Meta                    linkMeta
			Codes                   []string // Pase Combo: más pedidos para la misma vinculación
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]string{"error": "bad_request"})
			return
		}
		body.Code = strings.ToUpper(strings.TrimSpace(body.Code))
		phone := notDigits.ReplaceAllString(body.Phone, "")
		if !stkRe.MatchString(body.Code) || (body.Mode != "phone" && body.Mode != "qr") || (body.Mode == "phone" && (len(phone) < 8 || len(phone) > 15 || phone[0] == '0')) {
			writeJSON(w, 400, map[string]string{"error": "bad_request"})
			return
		}
		if msgs[body.Lang] == nil {
			body.Lang = "es"
		}
		var extra []string
		for _, c := range body.Codes {
			c = strings.ToUpper(strings.TrimSpace(c))
			if stkRe.MatchString(c) && c != body.Code && len(extra) < maxCombo-1 {
				extra = append(extra, c)
			}
		}
		s, err := startLink(body.Code, body.Mode, phone, body.Lang, body.Meta, extra)
		switch {
		case errors.Is(err, errNotFound):
			writeJSON(w, 404, map[string]string{"error": "not_found"})
		case errors.Is(err, errBusy):
			writeJSON(w, 409, map[string]string{"error": "busy"})
		case errors.Is(err, errFull):
			writeJSON(w, 503, map[string]string{"error": "full"})
		case errors.Is(err, errRateLimited):
			log.Warnf("link %s: %v", body.Code, err)
			writeJSON(w, 429, map[string]string{"error": "rate_limited"})
		case err != nil:
			log.Warnf("link %s: %v", body.Code, err)
			writeJSON(w, 502, map[string]string{"error": "link_failed"})
		default:
			links.Lock()
			out := *s
			links.Unlock()
			writeJSON(w, 200, out)
		}
	})
	mux.HandleFunc("POST /process/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		id := r.PathValue("id")
		if !uuidRe.MatchString(id) {
			writeJSON(w, 400, map[string]string{"error": "bad_request"})
			return
		}
		processLater(id)
		writeJSON(w, 202, map[string]string{"status": "queued"})
	})
	mux.HandleFunc("DELETE /link/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		if !cancelLink(r.PathValue("id")) {
			writeJSON(w, 409, map[string]string{"error": "not_cancellable"})
			return
		}
		writeJSON(w, 200, map[string]string{"status": "cancelled"})
	})
	mux.HandleFunc("GET /link/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		links.Lock()
		s, ok := links.m[r.PathValue("id")]
		var out linkSession
		if ok {
			out = *s
		}
		links.Unlock()
		if !ok {
			writeJSON(w, 404, map[string]string{"error": "not_found"})
			return
		}
		writeJSON(w, 200, out)
	})
}

var notDigits = regexp.MustCompile(`[^0-9]`)

// cancelLink corta una vinculación que todavía no se completó (para pedir un código nuevo).
// Si ya se vinculó y está enviando, no se corta.
func cancelLink(id string) bool {
	links.Lock()
	defer links.Unlock()
	s, ok := links.m[id]
	if !ok || s.Status != "waiting" {
		return false
	}
	s.Status, s.PairCode, s.QR = "cancelled", "", ""
	if s.cancel != nil {
		s.cancel()
	}
	return true
}
