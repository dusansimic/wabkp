//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waMmsRetry"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/dusansimic/wabkp/backend/internal/wa"
	"github.com/dusansimic/wabkp/backend/internal/wa/watest"
)

// Prefix is the URL path of the control API.
const Prefix = "/__e2e/"

// maxAccountScan is how far Accounts looks for account IDs.
const maxAccountScan = 1000

// Wrap returns a handler that serves the control API under /__e2e/ and passes
// all other requests to next.
func (f *Fake) Wrap(next http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+Prefix+"health", f.hHealth)
	mux.HandleFunc("GET "+Prefix+"fixture", f.hFixture)
	mux.HandleFunc("GET "+Prefix+"accounts", f.hAccounts)
	mux.HandleFunc("POST "+Prefix+"accounts/link", f.hLink)
	mux.HandleFunc("POST "+Prefix+"pairing/complete", f.hPairingComplete)
	mux.HandleFunc("POST "+Prefix+"accounts/{id}/history-sync", f.hHistorySync)
	mux.HandleFunc("POST "+Prefix+"accounts/{id}/live-message", f.hLiveMessage)
	mux.HandleFunc("POST "+Prefix+"accounts/{id}/media-retry", f.hMediaRetry)
	mux.HandleFunc("POST "+Prefix+"accounts/{id}/logout", f.hLogout)
	mux.HandleFunc("POST "+Prefix+"accounts/{id}/temporary-ban", f.hTemporaryBan)
	mux.HandleFunc("POST "+Prefix+"media/mode", f.hMediaMode)
	mux.HandleFunc("GET "+Prefix+"downloads", f.hDownloads)
	mux.HandleFunc("GET "+Prefix+"retries", f.hRetries)
	mux.HandleFunc("POST "+Prefix+"reset", f.hReset)
	mux.HandleFunc(Prefix, func(w http.ResponseWriter, r *http.Request) {
		fail(w, http.StatusNotFound, "unknown control endpoint %s %s", r.Method, r.URL.Path)
	})
	mux.Handle("/", next)
	return mux
}

type httpError struct {
	status int
	msg    string
}

func (e *httpError) Error() string { return e.msg }

func newErr(status int, format string, args ...any) error {
	return &httpError{status: status, msg: fmt.Sprintf(format, args...)}
}

func fail(w http.ResponseWriter, status int, format string, args ...any) {
	reply(w, status, map[string]string{"error": fmt.Sprintf(format, args...)})
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// handle turns a function that returns a value or an error into a handler.
func handle(fn func(r *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := fn(r)
		if err != nil {
			var he *httpError
			if errors.As(err, &he) {
				fail(w, he.status, "%s", he.msg)
				return
			}
			fail(w, http.StatusInternalServerError, "%s", err.Error())
			return
		}
		if v == nil {
			v = map[string]bool{"ok": true}
		}
		reply(w, http.StatusOK, v)
	}
}

// decode reads the JSON body. An empty body is allowed.
func decode(r *http.Request, v any) error {
	if r.Body == nil || r.ContentLength == 0 {
		return nil
	}
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return newErr(http.StatusBadRequest, "bad JSON body: %v", err)
	}
	return nil
}

func accountID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, newErr(http.StatusBadRequest, "bad account id %q", r.PathValue("id"))
	}
	return id, nil
}

func (f *Fake) clientOf(r *http.Request) (*client, error) {
	id, err := accountID(r)
	if err != nil {
		return nil, err
	}
	c, err := f.forAccount(id)
	if err != nil {
		return nil, newErr(http.StatusNotFound, "%v", err)
	}
	return c, nil
}

func (f *Fake) hHealth(w http.ResponseWriter, r *http.Request) {
	handle(func(*http.Request) (any, error) { return map[string]any{"ok": true, "e2e": true}, nil })(w, r)
}

func (f *Fake) hFixture(w http.ResponseWriter, r *http.Request) {
	handle(func(*http.Request) (any, error) { return f.Fixture, nil })(w, r)
}

// accountInfo is one linked account in the answer of GET accounts.
type accountInfo struct {
	AccountID int64  `json:"account_id"`
	JID       string `json:"jid"`
	Connected bool   `json:"connected"`
}

// accounts lists the accounts that have a fake client. The manager has no
// list method, so it asks for the IDs one by one.
func (f *Fake) accounts() []accountInfo {
	f.mu.Lock()
	m := f.manager
	f.mu.Unlock()
	var out []accountInfo
	if m == nil {
		return out
	}
	for id := int64(1); id <= maxAccountScan; id++ {
		if cli, ok := m.Client(id); ok {
			out = append(out, accountInfo{AccountID: id, JID: cli.JID().String(), Connected: cli.IsConnected()})
		}
	}
	return out
}

func (f *Fake) hAccounts(w http.ResponseWriter, r *http.Request) {
	handle(func(*http.Request) (any, error) {
		return map[string]any{"accounts": f.accounts(), "pairing_pending": f.pending() != nil}, nil
	})(w, r)
}

// pairBody is the body of link and pairing/complete.
type pairBody struct {
	// JID is the phone number to use, digits only. Default: a new number.
	Number   string `json:"number"`
	PushName string `json:"push_name"`
}

// identity picks the JID, LID and push name of a new account.
func (f *Fake) identity(b pairBody) (jid, lid types.JID, push string) {
	number := b.Number
	if number == "" {
		f.mu.Lock()
		f.pairN++
		number = fmt.Sprintf("1555100%04d", f.pairN)
		f.mu.Unlock()
	}
	push = b.PushName
	if push == "" {
		push = "E2E Owner " + number[len(number)-4:]
	}
	jid = types.NewADJID(number, 0, 12)
	lid = types.NewJID("90"+number, types.HiddenUserServer)
	return jid, lid, push
}

// accountIDOf finds the account ID of a paired client. It returns 0 if there is none.
func (f *Fake) accountIDOf(c *client) int64 {
	f.mu.Lock()
	m := f.manager
	f.mu.Unlock()
	if m == nil {
		return 0
	}
	for id := int64(1); id <= maxAccountScan; id++ {
		if cli, ok := m.Client(id); ok && cli == wa.Client(c) {
			return id
		}
	}
	return 0
}

// hPairingComplete finishes the pairing that the UI started (QR code or pair code).
func (f *Fake) hPairingComplete(w http.ResponseWriter, r *http.Request) {
	handle(func(r *http.Request) (any, error) {
		var b pairBody
		if err := decode(r, &b); err != nil {
			return nil, err
		}
		c := f.pending()
		if c == nil {
			return nil, newErr(http.StatusConflict, "no pairing is waiting for a scan")
		}
		jid, lid, push := f.identity(b)
		if err := c.pair(r.Context(), jid, lid, push); err != nil {
			return nil, err
		}
		return map[string]any{"account_id": f.accountIDOf(c), "jid": jid.String(), "push_name": push}, nil
	})(w, r)
}

// hLink starts a pairing on the server side and completes it. It is a shortcut
// for tests that need a linked account but do not test the pairing screen.
func (f *Fake) hLink(w http.ResponseWriter, r *http.Request) {
	handle(func(r *http.Request) (any, error) {
		var b pairBody
		if err := decode(r, &b); err != nil {
			return nil, err
		}
		f.mu.Lock()
		m := f.manager
		f.mu.Unlock()
		if m == nil {
			return nil, newErr(http.StatusServiceUnavailable, "the fake is not attached to the manager yet")
		}
		p, err := m.StartPairing(context.WithoutCancel(r.Context()))
		if errors.Is(err, wa.ErrPairingInProgress) {
			return nil, newErr(http.StatusConflict, "%v", err)
		}
		if err != nil {
			return nil, err
		}
		ended := make(chan struct{})
		go func() {
			for range p.Events() { // drain until the pairing ends
			}
			close(ended)
		}()
		c, err := f.waitPending(r.Context())
		if err != nil {
			p.Cancel()
			return nil, err
		}
		jid, lid, push := f.identity(b)
		if err := c.pair(r.Context(), jid, lid, push); err != nil {
			p.Cancel()
			return nil, err
		}
		select { // the pairing ends after it reports the account
		case <-ended:
		case <-time.After(10 * time.Second):
			p.Cancel()
		}
		id := f.accountIDOf(c)
		if id == 0 {
			return nil, errors.New("the account was not created")
		}
		return map[string]any{"account_id": id, "jid": jid.String(), "push_name": push}, nil
	})(w, r)
}

// waitPending waits until a client is ready to be paired.
func (f *Fake) waitPending(ctx context.Context) (*client, error) {
	deadline := time.After(10 * time.Second)
	for {
		if c := f.pending(); c != nil {
			return c, nil
		}
		select {
		case <-deadline:
			return nil, errors.New("timeout: no client asked for a QR code")
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

type historyBody struct {
	// Chunks limits the delivery to the first N chunks (default: all).
	Chunks int `json:"chunks"`
}

// hHistorySync delivers the fixture as history sync chunks. The progress of
// the last chunk is 100.
func (f *Fake) hHistorySync(w http.ResponseWriter, r *http.Request) {
	handle(func(r *http.Request) (any, error) {
		var b historyBody
		if err := decode(r, &b); err != nil {
			return nil, err
		}
		c, err := f.clientOf(r)
		if err != nil {
			return nil, err
		}
		const total = 2
		n := total
		if b.Chunks > 0 && b.Chunks < total {
			n = b.Chunks
		}
		for i := range n {
			progress := uint32((i + 1) * 100 / total)
			if i == total-1 {
				progress = 100
			}
			if !c.Emit(&events.HistorySync{Data: f.Fixture.historyChunk(i, progress)}) {
				return nil, fmt.Errorf("the app rejected history chunk %d (it would be sent again)", i)
			}
		}
		return map[string]any{"chunks": n}, nil
	})(w, r)
}

type liveBody struct {
	Chat     string `json:"chat"`
	Text     string `json:"text"`
	ID       string `json:"id"`
	FromMe   bool   `json:"from_me"`
	Sender   string `json:"sender"`
	PushName string `json:"push_name"`
	// Media is the name of a fixture file to send (for example "alice-sunset.png").
	Media string `json:"media"`
	// Time is RFC 3339. Default: now.
	Time string `json:"time"`
}

// hLiveMessage delivers one live message (text, or a fixture file with a caption).
func (f *Fake) hLiveMessage(w http.ResponseWriter, r *http.Request) {
	handle(func(r *http.Request) (any, error) {
		var b liveBody
		if err := decode(r, &b); err != nil {
			return nil, err
		}
		c, err := f.clientOf(r)
		if err != nil {
			return nil, err
		}
		chat, err := types.ParseJID(b.Chat)
		if err != nil || chat.IsEmpty() {
			return nil, newErr(http.StatusBadRequest, "bad chat JID %q", b.Chat)
		}
		ts := time.Now()
		if b.Time != "" {
			if ts, err = time.Parse(time.RFC3339, b.Time); err != nil {
				return nil, newErr(http.StatusBadRequest, "bad time: %v", err)
			}
		}
		f.mu.Lock()
		f.liveN++
		n := f.liveN
		f.mu.Unlock()
		id := b.ID
		if id == "" {
			id = fmt.Sprintf("E2ELIVE%05d", n)
		}
		sender := chat
		if b.Sender != "" {
			if sender, err = types.ParseJID(b.Sender); err != nil {
				return nil, newErr(http.StatusBadRequest, "bad sender JID: %v", err)
			}
		}
		var content *waE2E.Message
		if b.Media != "" {
			md := f.Fixture.mediaAt("/v/t62.e2e/" + b.Media)
			if md == nil {
				return nil, newErr(http.StatusBadRequest, "unknown fixture file %q", b.Media)
			}
			content = mediaContent(&Message{Kind: md.Kind, Text: b.Text, Media: md})
		} else {
			content = &waE2E.Message{Conversation: proto.String(b.Text)}
		}
		evt := &events.Message{
			Info: types.MessageInfo{
				MessageSource: types.MessageSource{
					Chat: chat, Sender: sender, IsFromMe: b.FromMe, IsGroup: chat.Server == types.GroupServer,
				},
				ID: id, Timestamp: ts, PushName: b.PushName,
			},
			Message: content, RawMessage: content,
		}
		if !c.Emit(evt) {
			return nil, errors.New("the app rejected the message (it would be sent again)")
		}
		return map[string]any{"id": id}, nil
	})(w, r)
}

type retryBody struct {
	Chat      string `json:"chat"`
	MessageID string `json:"message_id"`
	// Result is "success" (the phone uploads the file again) or "not_found".
	Result string `json:"result"`
}

// hMediaRetry sends the answer of the phone to a media retry request. On
// success the new link points to the same fixture file, and the file is served
// even if it was set to fail (the new path is another path).
func (f *Fake) hMediaRetry(w http.ResponseWriter, r *http.Request) {
	handle(func(r *http.Request) (any, error) {
		var b retryBody
		if err := decode(r, &b); err != nil {
			return nil, err
		}
		c, err := f.clientOf(r)
		if err != nil {
			return nil, err
		}
		chat, err := types.ParseJID(b.Chat)
		if err != nil {
			return nil, newErr(http.StatusBadRequest, "bad chat JID %q", b.Chat)
		}
		msg := f.Fixture.message(b.Chat, b.MessageID)
		if msg == nil || msg.Media == nil {
			return nil, newErr(http.StatusBadRequest, "message %q of %q has no fixture file", b.MessageID, b.Chat)
		}
		var evt *events.MediaRetry
		switch b.Result {
		case "success":
			evt = watest.MediaRetryEvent(msg.ID, chat, msg.Media.key, waMmsRetry.MediaRetryNotification_SUCCESS, msg.Media.DirectPath+"?retry=1")
		case "not_found":
			evt = watest.MediaRetryEvent(msg.ID, chat, msg.Media.key, waMmsRetry.MediaRetryNotification_NOT_FOUND, "")
		default:
			return nil, newErr(http.StatusBadRequest, "result must be success or not_found")
		}
		if !c.Emit(evt) {
			return nil, errors.New("the app rejected the media retry answer")
		}
		return nil, nil
	})(w, r)
}

// hLogout makes the phone unlink the device (LoggedOut event).
func (f *Fake) hLogout(w http.ResponseWriter, r *http.Request) {
	handle(func(r *http.Request) (any, error) {
		c, err := f.clientOf(r)
		if err != nil {
			return nil, err
		}
		if err := c.loggedOut(r.Context()); err != nil {
			return nil, err
		}
		return nil, nil
	})(w, r)
}

type banBody struct {
	// Seconds is how long the ban lasts. Default 3600.
	Seconds int `json:"seconds"`
}

// hTemporaryBan sends a TemporaryBan event.
func (f *Fake) hTemporaryBan(w http.ResponseWriter, r *http.Request) {
	handle(func(r *http.Request) (any, error) {
		var b banBody
		if err := decode(r, &b); err != nil {
			return nil, err
		}
		if b.Seconds <= 0 {
			b.Seconds = 3600
		}
		c, err := f.clientOf(r)
		if err != nil {
			return nil, err
		}
		if !c.Emit(&events.TemporaryBan{Code: events.TempBanReason(103), Expire: time.Duration(b.Seconds) * time.Second}) {
			return nil, errors.New("the app rejected the event")
		}
		return nil, nil
	})(w, r)
}

type modeBody struct {
	// Name is the name of a fixture file, for example "dave-expired.png". Empty: all files.
	Name string `json:"name"`
	// Mode is ok, expired (HTTP 410, starts the retry flow) or error.
	Mode string `json:"mode"`
}

// hMediaMode sets how the download of a file ends.
func (f *Fake) hMediaMode(w http.ResponseWriter, r *http.Request) {
	handle(func(r *http.Request) (any, error) {
		var b modeBody
		if err := decode(r, &b); err != nil {
			return nil, err
		}
		path := ""
		if b.Name != "" {
			path = "/v/t62.e2e/" + b.Name
		}
		if err := f.SetMode(path, b.Mode); err != nil {
			return nil, newErr(http.StatusBadRequest, "%v", err)
		}
		return nil, nil
	})(w, r)
}

func (f *Fake) hDownloads(w http.ResponseWriter, r *http.Request) {
	handle(func(*http.Request) (any, error) { return map[string]any{"downloads": f.Downloads()}, nil })(w, r)
}

func (f *Fake) hRetries(w http.ResponseWriter, r *http.Request) {
	handle(func(*http.Request) (any, error) { return map[string]any{"retries": f.Retries()}, nil })(w, r)
}

// hReset clears the logs of downloads and retries and the download modes.
func (f *Fake) hReset(w http.ResponseWriter, r *http.Request) {
	handle(func(*http.Request) (any, error) {
		f.mu.Lock()
		f.downloads, f.retries, f.modes = nil, nil, make(map[string]string)
		f.mu.Unlock()
		return nil, nil
	})(w, r)
}
