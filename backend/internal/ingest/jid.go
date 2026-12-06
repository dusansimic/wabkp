package ingest

import (
	"context"
	"sync"

	"go.mau.fi/whatsmeow/types"
)

// Kinds of chats, as stored in app.chats.kind.
const (
	ChatKindDM         = "dm"
	ChatKindGroup      = "group"
	ChatKindCommunity  = "community"
	ChatKindBroadcast  = "broadcast"
	ChatKindNewsletter = "newsletter"
)

// chatKind gives the kind of chat for a JID. isParentGroup marks the
// announcement group of a community.
func chatKind(jid types.JID, isParentGroup bool) string {
	switch jid.Server {
	case types.GroupServer:
		if isParentGroup {
			return ChatKindCommunity
		}
		return ChatKindGroup
	case types.BroadcastServer:
		return ChatKindBroadcast
	case types.NewsletterServer:
		return ChatKindNewsletter
	default:
		return ChatKindDM
	}
}

// isTrackedChat tells if a JID is a chat that wabkp lists. Status updates
// (status@broadcast) are not chats.
func isTrackedChat(jid types.JID) bool {
	if jid.IsEmpty() || jid == types.StatusBroadcastJID {
		return false
	}
	return true
}

func isPhoneJID(jid types.JID) bool { return jid.Server == types.DefaultUserServer }

func isLID(jid types.JID) bool { return jid.Server == types.HiddenUserServer }

// LIDLookup is the part of the whatsmeow LID store that the resolver uses.
type LIDLookup interface {
	GetPNForLID(ctx context.Context, lid types.JID) (types.JID, error)
	GetLIDForPN(ctx context.Context, pn types.JID) (types.JID, error)
}

// Resolver maps between the phone JID and the LID of a user. Chats and
// senders are keyed by the phone JID when it is known. The resolver caches
// answers, so make a new one for each operation.
type Resolver struct {
	lids LIDLookup

	mu    sync.Mutex
	cache map[types.JID][2]types.JID
}

// NewResolver returns a resolver. lids can be nil, then no mapping is known.
func NewResolver(lids LIDLookup) *Resolver {
	return &Resolver{lids: lids, cache: make(map[types.JID][2]types.JID)}
}

// Canonical returns the preferred JID and the other form. The device part is
// removed. For a LID with a known phone JID the phone JID is primary. For a
// phone JID the LID is the alternative if it is known. Other JIDs (groups,
// broadcasts) are returned unchanged with an empty alternative.
func (r *Resolver) Canonical(ctx context.Context, jid types.JID) (primary, alt types.JID) {
	jid = jid.ToNonAD()
	if r == nil || r.lids == nil || (!isLID(jid) && !isPhoneJID(jid)) {
		return jid, types.EmptyJID
	}
	r.mu.Lock()
	if v, ok := r.cache[jid]; ok {
		r.mu.Unlock()
		return v[0], v[1]
	}
	r.mu.Unlock()

	primary, alt = jid, types.EmptyJID
	if isLID(jid) {
		if pn, err := r.lids.GetPNForLID(ctx, jid); err == nil && !pn.IsEmpty() {
			primary, alt = pn.ToNonAD(), jid
		}
	} else if lid, err := r.lids.GetLIDForPN(ctx, jid); err == nil && !lid.IsEmpty() {
		alt = lid.ToNonAD()
	}
	r.mu.Lock()
	r.cache[jid] = [2]types.JID{primary, alt}
	r.mu.Unlock()
	return primary, alt
}

// CanonicalString is Canonical for a JID text. A text that is not a JID is
// returned unchanged.
func (r *Resolver) CanonicalString(ctx context.Context, s string) (primary, alt string) {
	jid, err := types.ParseJID(s)
	if err != nil {
		return s, ""
	}
	p, a := r.Canonical(ctx, jid)
	if a.IsEmpty() {
		return p.String(), ""
	}
	return p.String(), a.String()
}

// ApplySender sets the preferred sender form of a message. It keeps an
// alternative that the event itself carried if the store knows none.
func (r *Resolver) ApplySender(ctx context.Context, nm *NormalizedMessage) {
	if nm.SenderJID == "" {
		return
	}
	primary, alt := r.CanonicalString(ctx, nm.SenderJID)
	if alt == "" && nm.SenderAltJID != primary {
		alt = nm.SenderAltJID
	}
	nm.SenderJID, nm.SenderAltJID = primary, alt
}
