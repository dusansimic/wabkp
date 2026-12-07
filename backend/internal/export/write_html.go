package export

import (
	"context"
	"embed"
	"fmt"
	"html/template"
	"io"
	"path"
	"slices"
	"time"
)

//go:embed templates/*.html
var templateFS embed.FS

var htmlTemplates = template.Must(template.New("export").Funcs(template.FuncMap{
	"kind":    KindName,
	"time":    func(t time.Time) string { return t.Format("15:04") },
	"stamp":   func(t time.Time) string { return t.Format("2006-01-02 15:04:05") },
	"size":    humanSize,
	"base":    path.Base,
	"missing": func() string { return MediaMissingText },
}).ParseFS(templateFS, "templates/*.html"))

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

type monthHead struct {
	ChatName string
	Month    string
	Zone     string
	Prev     string
	Next     string
}

type htmlMsg struct {
	V *View
	// Day is set for the first message of a day. It makes the day separator.
	Day string
}

// writeHTML writes chats/{slug}/{yyyy-mm}.html, one page per month. The pages
// link to the previous and the next month. The files have no script.
func (cr *chatRun) writeHTML(ctx context.Context, countMessages bool) error {
	var (
		w     io.Writer
		bw    *entryWriter
		month string
		day   string
	)
	closeMonth := func() error {
		if bw == nil {
			return nil
		}
		head := cr.monthHead(month)
		if err := htmlTemplates.ExecuteTemplate(bw, "month-foot", head); err != nil {
			return err
		}
		err := bw.Close()
		bw = nil
		return err
	}
	err := cr.views(ctx, countMessages, func(v *View) error {
		m := v.Ts.Format("2006-01")
		if m != month || bw == nil {
			if err := closeMonth(); err != nil {
				return err
			}
			month, day = m, ""
			var err error
			bw, err = cr.openEntry("chats/" + cr.slug + "/" + m + ".html")
			if err != nil {
				return err
			}
			w = bw
			if err := htmlTemplates.ExecuteTemplate(w, "month-head", cr.monthHead(m)); err != nil {
				return err
			}
		}
		msg := htmlMsg{V: v}
		if d := v.Ts.Format("Monday, 2 January 2006"); d != day {
			day, msg.Day = d, d
		}
		return htmlTemplates.ExecuteTemplate(w, "msg", msg)
	})
	if err != nil {
		return err
	}
	return closeMonth()
}

func (cr *chatRun) monthHead(month string) monthHead {
	h := monthHead{ChatName: cr.chat.Name, Month: month, Zone: cr.loc.String()}
	if h.ChatName == "" {
		h.ChatName = PhoneOf(cr.chat.JID)
	}
	if i := slices.Index(cr.months, month); i >= 0 {
		if i > 0 {
			h.Prev = cr.months[i-1]
		}
		if i+1 < len(cr.months) {
			h.Next = cr.months[i+1]
		}
	}
	return h
}

type indexChat struct {
	Name, Kind, Slug string
	Count            int64
	First, Last      string
	Months           []string
}

// writeIndexHTML writes index.html with the list of the chats.
func (r *run) writeIndexHTML() error {
	data := struct {
		ExportedAt string
		Zone       string
		Chats      []indexChat
	}{ExportedAt: r.now.Format("2006-01-02 15:04"), Zone: r.loc.String()}
	for _, s := range r.summary {
		name := s.Chat.Name
		if name == "" {
			name = PhoneOf(s.Chat.JID)
		}
		data.Chats = append(data.Chats, indexChat{
			Name: name, Kind: s.Chat.Kind, Slug: s.Slug, Count: s.Count,
			First: s.First.Format("2006-01-02"), Last: s.Last.Format("2006-01-02"), Months: s.Months,
		})
	}
	return r.textFile("index.html", func(w io.Writer) error {
		return htmlTemplates.ExecuteTemplate(w, "index", data)
	})
}
