package watest

import (
	"context"
	"sync"

	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
)

// MemLIDs is an in-memory store.LIDStore.
type MemLIDs struct {
	mu  sync.Mutex
	pn  map[types.JID]types.JID // LID to phone JID
	lid map[types.JID]types.JID // phone JID to LID
}

var _ store.LIDStore = (*MemLIDs)(nil)

// NewMemLIDs returns an empty store.
func NewMemLIDs() *MemLIDs {
	return &MemLIDs{pn: map[types.JID]types.JID{}, lid: map[types.JID]types.JID{}}
}

// Add saves one mapping.
func (m *MemLIDs) Add(lid, pn types.JID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pn[lid.ToNonAD()] = pn.ToNonAD()
	m.lid[pn.ToNonAD()] = lid.ToNonAD()
}

func (m *MemLIDs) PutManyLIDMappings(_ context.Context, mappings []store.LIDMapping) error {
	for _, x := range mappings {
		m.Add(x.LID, x.PN)
	}
	return nil
}

func (m *MemLIDs) PutLIDMapping(_ context.Context, lid, jid types.JID) error {
	m.Add(lid, jid)
	return nil
}

func (m *MemLIDs) GetPNForLID(_ context.Context, lid types.JID) (types.JID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pn[lid.ToNonAD()], nil
}

func (m *MemLIDs) GetLIDForPN(_ context.Context, pn types.JID) (types.JID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lid[pn.ToNonAD()], nil
}

func (m *MemLIDs) GetManyLIDsForPNs(_ context.Context, pns []types.JID) (map[types.JID]types.JID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[types.JID]types.JID{}
	for _, pn := range pns {
		if lid, ok := m.lid[pn.ToNonAD()]; ok {
			out[pn] = lid
		}
	}
	return out, nil
}

// MemContacts is an in-memory store.ContactStore.
type MemContacts struct {
	mu       sync.Mutex
	contacts map[types.JID]types.ContactInfo
}

var _ store.ContactStore = (*MemContacts)(nil)

// NewMemContacts returns an empty store.
func NewMemContacts() *MemContacts {
	return &MemContacts{contacts: map[types.JID]types.ContactInfo{}}
}

// Set saves a contact entry.
func (m *MemContacts) Set(jid types.JID, info types.ContactInfo) {
	m.mu.Lock()
	defer m.mu.Unlock()
	info.Found = true
	m.contacts[jid.ToNonAD()] = info
}

func (m *MemContacts) PutPushName(_ context.Context, user types.JID, pushName string) (bool, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.contacts[user.ToNonAD()]
	old := c.PushName
	c.Found, c.PushName = true, pushName
	m.contacts[user.ToNonAD()] = c
	return old != pushName, old, nil
}

func (m *MemContacts) PutBusinessName(_ context.Context, user types.JID, name string) (bool, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.contacts[user.ToNonAD()]
	old := c.BusinessName
	c.Found, c.BusinessName = true, name
	m.contacts[user.ToNonAD()] = c
	return old != name, old, nil
}

func (m *MemContacts) PutContactName(_ context.Context, user types.JID, fullName, firstName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.contacts[user.ToNonAD()]
	c.Found, c.FullName, c.FirstName = true, fullName, firstName
	m.contacts[user.ToNonAD()] = c
	return nil
}

func (m *MemContacts) PutAllContactNames(ctx context.Context, list []store.ContactEntry) error {
	for _, e := range list {
		if err := m.PutContactName(ctx, e.JID, e.FullName, e.FirstName); err != nil {
			return err
		}
	}
	return nil
}

func (m *MemContacts) PutManyRedactedPhones(context.Context, []store.RedactedPhoneEntry) error {
	return nil
}

func (m *MemContacts) GetContact(_ context.Context, user types.JID) (types.ContactInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.contacts[user.ToNonAD()], nil
}

func (m *MemContacts) GetAllContacts(context.Context) (map[types.JID]types.ContactInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[types.JID]types.ContactInfo, len(m.contacts))
	for k, v := range m.contacts {
		out[k] = v
	}
	return out, nil
}
