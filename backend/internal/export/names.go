package export

import (
	"context"
	"strings"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
)

// YouName is the name of the account owner in exports.
const YouName = "You"

// NameQueries reads participant names. *sqlcgen.Queries does.
type NameQueries interface {
	ListParticipantNames(ctx context.Context, arg sqlcgen.ListParticipantNamesParams) ([]sqlcgen.ListParticipantNamesRow, error)
}

// Names resolves JIDs to display names: address book name, then push name,
// then the phone number. Results are cached. It is not safe for concurrent use.
type Names struct {
	q         NameQueries
	accountID int64
	cache     map[string]string
}

// NewNames returns a resolver for the participants of one account.
func NewNames(q NameQueries, accountID int64) *Names {
	return &Names{q: q, accountID: accountID, cache: map[string]string{}}
}

// Load reads the names of the JIDs that are not cached yet, in one query.
func (n *Names) Load(ctx context.Context, jids []string) error {
	var missing []string
	for _, j := range jids {
		if _, ok := n.cache[j]; !ok && j != "" {
			missing = append(missing, j)
			n.cache[j] = "" // also remember JIDs without a stored name
		}
	}
	if len(missing) == 0 {
		return nil
	}
	rows, err := n.q.ListParticipantNames(ctx, sqlcgen.ListParticipantNamesParams{AccountID: n.accountID, Jids: missing})
	if err != nil {
		return err
	}
	for _, r := range rows {
		name := r.DisplayName
		if name == "" {
			name = r.PushName
		}
		if name == "" {
			continue
		}
		for _, j := range []string{r.Jid, r.AltJid} {
			if j == "" {
				continue
			}
			if old, ok := n.cache[j]; ok && old == "" {
				n.cache[j] = name
			}
		}
	}
	return nil
}

// Name gives the name for a sender. It uses only loaded names, so call Load
// first. fromMe gives "You".
func (n *Names) Name(jid string, fromMe bool) string {
	if fromMe {
		return YouName
	}
	if name := n.cache[jid]; name != "" {
		return name
	}
	return PhoneOf(jid)
}

// PhoneOf makes a readable label from a JID: "+381641234567" for a phone JID.
func PhoneOf(jid string) string {
	user, server, _ := strings.Cut(jid, "@")
	user, _, _ = strings.Cut(user, ":")
	switch {
	case user == "":
		return "Unknown"
	case server == "s.whatsapp.net" || server == "":
		return "+" + user
	}
	return "Unknown (" + user + ")"
}
