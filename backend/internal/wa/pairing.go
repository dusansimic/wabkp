package wa

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"go.mau.fi/whatsmeow"
)

var (
	// ErrPairingInProgress means a pairing runs already. Only one at a time.
	ErrPairingInProgress = errors.New("another pairing is already running")
	// ErrPairingNotFound means there is no running pairing with that ID.
	ErrPairingNotFound = errors.New("pairing not found")
	// ErrInvalidPhone means the phone number cannot be used for a pair code.
	ErrInvalidPhone = errors.New("invalid phone number")
)

const (
	// pairingMaxDuration stops a pairing that runs longer than the QR codes.
	// WhatsApp gives about 160 s of QR codes.
	pairingMaxDuration = 4 * time.Minute
	// pairCodeReadyTimeout is how long RequestPairCode waits for the
	// connection to WhatsApp.
	pairCodeReadyTimeout = 15 * time.Second
	// pairedSaveTimeout is how long the stream waits for the account to be saved
	// after WhatsApp confirms the pairing.
	pairedSaveTimeout = 15 * time.Second
)

// PairingEvent is one message of a pairing. It is one of QRCodeEvent,
// PairCodeEvent, PairedEvent, ExpiredEvent, UnsupportedEvent, ErrorEvent.
// The last four end the pairing.
type PairingEvent interface{ pairingEvent() }

// QRCodeEvent is a new QR code to show. It is valid for ExpiresIn.
type QRCodeEvent struct {
	Code      string
	ExpiresIn time.Duration
}

// PairCodeEvent is the code for "link with phone number".
type PairCodeEvent struct{ Code string }

// PairedEvent ends a successful pairing.
type PairedEvent struct{ Account Account }

// ExpiredEvent ends a pairing whose QR codes all ran out.
type ExpiredEvent struct{}

// UnsupportedEvent ends a pairing that WhatsApp wants to do in a way wabkp
// cannot do (passkey).
type UnsupportedEvent struct{ Reason string }

// ErrorEvent ends a pairing that failed.
type ErrorEvent struct{ Message string }

func (QRCodeEvent) pairingEvent()      {}
func (PairCodeEvent) pairingEvent()    {}
func (PairedEvent) pairingEvent()      {}
func (ExpiredEvent) pairingEvent()     {}
func (UnsupportedEvent) pairingEvent() {}
func (ErrorEvent) pairingEvent()       {}

// Pairing is one running pairing of a new account.
type Pairing struct {
	// ID identifies the pairing in RequestPairCode.
	ID string

	m      *Manager
	h      *managed
	ctx    context.Context
	cancel context.CancelFunc
	events chan PairingEvent
	// ready is closed when the first QR code arrived. Then the connection is
	// up and PairPhone works.
	ready chan struct{}
	// done is closed when the pairing has ended and is cleaned up.
	done chan struct{}
}

// Events returns the events of the pairing. The channel is closed after the
// pairing ended and was cleaned up.
func (p *Pairing) Events() <-chan PairingEvent { return p.events }

// Cancel stops the pairing and waits until it is cleaned up. An unused device
// is removed. It is safe to call it more than once.
func (p *Pairing) Cancel() {
	p.cancel()
	<-p.done
}

// StartPairing begins to link a new account. ctx limits the pairing: when it
// ends, the pairing is cancelled. Only one pairing can run at a time.
func (m *Manager) StartPairing(ctx context.Context) (*Pairing, error) {
	if !m.started.Load() {
		return nil, ErrNotStarted
	}
	m.pairMu.Lock()
	defer m.pairMu.Unlock()
	if m.pairing != nil {
		return nil, ErrPairingInProgress
	}

	id, err := newPairingID()
	if err != nil {
		return nil, err
	}
	// Nothing is stored in the database before the pairing succeeds.
	h := &managed{m: m, paired: make(chan pairResult, 1)}
	h.client = m.newClient(m.devices.NewDevice())
	h.handlerID = h.client.AddEventHandler(h.handle)

	pctx, cancel := context.WithTimeout(ctx, pairingMaxDuration)
	qr, err := h.client.GetQRChannel(pctx)
	if err == nil {
		// Connect with the manager context. The context of the request ends
		// when the stream closes, but a paired client must stay connected.
		err = h.client.Connect(m.ctx)
	}
	if err != nil {
		cancel()
		h.client.RemoveEventHandler(h.handlerID)
		h.client.Disconnect()
		return nil, fmt.Errorf("%w: %w", ErrConnectFailed, err)
	}

	p := &Pairing{
		ID:     id,
		m:      m,
		h:      h,
		ctx:    pctx,
		cancel: cancel,
		events: make(chan PairingEvent, 16),
		ready:  make(chan struct{}),
		done:   make(chan struct{}),
	}
	m.pairing = p
	go p.run(qr)
	return p, nil
}

// RequestPairCode returns a pair code for a running pairing. The code is also
// sent as PairCodeEvent.
func (m *Manager) RequestPairCode(ctx context.Context, pairingID, phone string) (string, error) {
	m.pairMu.Lock()
	p := m.pairing
	m.pairMu.Unlock()
	if p == nil || p.ID != pairingID {
		return "", ErrPairingNotFound
	}

	select {
	case <-p.ready:
	case <-p.done:
		return "", ErrPairingNotFound
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(pairCodeReadyTimeout):
		return "", fmt.Errorf("%w: connection to WhatsApp is not ready", ErrConnectFailed)
	}

	code, err := p.h.client.PairPhone(ctx, phone)
	if err != nil {
		return "", err
	}
	p.send(PairCodeEvent{Code: code})
	return code, nil
}

func newPairingID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("create pairing id: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// send queues an event. It gives up when the pairing is cancelled.
func (p *Pairing) send(ev PairingEvent) {
	select {
	case p.events <- ev:
	case <-p.ctx.Done():
	}
}

func (p *Pairing) run(qr <-chan whatsmeow.QRChannelItem) {
	defer close(p.done)
	defer close(p.events)
	paired := p.loop(qr)
	p.finish(paired)
}

// loop translates QR channel items to pairing events. It returns true when
// the account was paired and saved.
func (p *Pairing) loop(qr <-chan whatsmeow.QRChannelItem) bool {
	readyClosed := false
	for {
		select {
		case <-p.ctx.Done():
			if errors.Is(p.ctx.Err(), context.DeadlineExceeded) {
				p.sendFinal(ExpiredEvent{})
			}
			return false
		case item, ok := <-qr:
			if !ok {
				return false
			}
			switch item.Event {
			case whatsmeow.QRChannelEventCode:
				p.send(QRCodeEvent{Code: item.Code, ExpiresIn: item.Timeout})
				if !readyClosed {
					readyClosed = true
					close(p.ready)
				}
			case whatsmeow.QRChannelSuccess.Event:
				return p.waitPaired()
			case whatsmeow.QRChannelTimeout.Event:
				p.sendFinal(ExpiredEvent{})
				return false
			case whatsmeow.QRChannelClientOutdated.Event:
				p.sendFinal(ErrorEvent{Message: "WhatsApp rejected this version of wabkp. Update wabkp and try again."})
				return false
			case whatsmeow.QRChannelScannedWithoutMultidevice.Event:
				// The same code can be scanned again. Nothing to do.
				p.m.log.Warn("QR code scanned by a phone without multi-device")
			case whatsmeow.QRChannelErrUnexpectedEvent.Event:
				p.sendFinal(ErrorEvent{Message: "Unexpected connection state during pairing. Try again."})
				return false
			case whatsmeow.QRChannelEventError:
				msg := "pairing failed"
				if item.Error != nil {
					msg = item.Error.Error()
				}
				p.sendFinal(ErrorEvent{Message: msg})
				return false
			case whatsmeow.QRChannelEventPasskeyRequest, whatsmeow.QRChannelEventPasskeyResponse:
				p.sendFinal(UnsupportedEvent{Reason: "WhatsApp asked for a passkey. wabkp does not support passkey pairing. Use the QR code or the phone number code instead."})
				return false
			default:
				p.m.log.Warn("unknown QR channel event", "event", item.Event)
			}
		}
	}
}

// waitPaired waits for the account row that onPairSuccess creates.
func (p *Pairing) waitPaired() bool {
	select {
	case res := <-p.h.paired:
		if res.err != nil {
			p.sendFinal(ErrorEvent{Message: "Paired, but saving the account failed: " + res.err.Error()})
			return false
		}
		p.sendFinal(PairedEvent{Account: res.account})
		return true
	case <-time.After(pairedSaveTimeout):
		p.sendFinal(ErrorEvent{Message: "Paired, but the account was not saved in time."})
		return false
	case <-p.ctx.Done():
		return false
	}
}

// sendFinal queues the last event. It does not stop when the request context
// is already cancelled by a timeout, so the client still gets the event.
func (p *Pairing) sendFinal(ev PairingEvent) {
	select {
	case p.events <- ev:
	default:
		// Buffer full: the consumer is gone or too slow. Drop the event.
	}
}

// finish frees the pairing slot and removes the client if it was not paired.
func (p *Pairing) finish(paired bool) {
	p.m.pairMu.Lock()
	if p.m.pairing == p {
		p.m.pairing = nil
	}
	p.m.pairMu.Unlock()
	p.cancel()
	if paired {
		return // the manager keeps the client
	}

	h := p.h
	if h.accountID.Load() != 0 {
		return // an account was created anyway, keep it
	}
	h.client.RemoveEventHandler(h.handlerID)
	h.client.Disconnect()
	// A device is only stored after WhatsApp confirmed the pairing. If the
	// account was not saved after that, remove the device from the phone and
	// from the database so no unused keys stay.
	if dev := h.client.Store(); dev != nil && dev.ID != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := dev.Delete(ctx); err != nil {
			p.m.log.Error("delete unused device", "error", err)
		}
	}
}
