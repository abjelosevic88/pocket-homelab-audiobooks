package server

import (
	"math"
	"net/http"
	"strconv"

	"github.com/abjelosevic88/pocket-homelab-audiobooks/internal/store"
	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

// Listed fields only (docs/records.md in pocket-homelab-core): GET
// /api/v1/pocket/records under its own scope pocket:records sends a reader
// such as Pocket Insights what a person listened to, cut down to the fields
// below: the books (title, author, narrator, series, genres, length, how far
// they got, finished), each listening session (book, day, when, minutes) and
// each finished book. Never descriptions, bookmarks or their notes, media
// files or paths on disk, devices or Audiobookshelf ids.
var records = &core.Records{Schema: "1"} // the contract; Meta and Kinds are the server's (recordsRoute)

// recordBook is one book the person listened to, finished or lined up.
type recordBook struct {
	ID              string   `json:"id"`
	Title           string   `json:"title"`
	Author          string   `json:"author"`
	Narrator        string   `json:"narrator"`
	Series          string   `json:"series"`
	Genres          []string `json:"genres"`
	DurationMinutes float64  `json:"duration_minutes"`
	ListenedMinutes float64  `json:"listened_minutes"`
	Sessions        int      `json:"sessions"`
	FirstListenedAt string   `json:"first_listened_at"`
	LastListenedAt  string   `json:"last_listened_at"`
	Finished        bool     `json:"finished"`
	FinishedAt      string   `json:"finished_at"`
	TimesFinished   int      `json:"times_finished"`
	UpNext          bool     `json:"up_next"`
	UpNextAddedAt   string   `json:"up_next_added_at"`
}

// recordListen is one listening session.
type recordListen struct {
	ID        int64    `json:"id"`
	BookID    string   `json:"book_id"`
	Title     string   `json:"title"`
	Author    string   `json:"author"`
	Narrator  string   `json:"narrator"`
	Series    string   `json:"series"`
	Genres    []string `json:"genres"`
	Day       string   `json:"day"`
	StartedAt string   `json:"started_at"`
	UpdatedAt string   `json:"updated_at"`
	Minutes   float64  `json:"minutes"`
	Source    string   `json:"source"`
}

// recordFinish is one book finished.
type recordFinish struct {
	ID              int64   `json:"id"`
	BookID          string  `json:"book_id"`
	Title           string  `json:"title"`
	Author          string  `json:"author"`
	Day             string  `json:"day"`
	FinishedAt      string  `json:"finished_at"`
	DurationMinutes float64 `json:"duration_minutes"`
}

func minutesOf(seconds int) float64 { return math.Round(float64(seconds)/60*100) / 100 }

// recordsRoute is the records route with this server's store behind it.
func (s *Server) recordsRoute() *core.Records {
	rs := *records
	rs.Meta = func(r *http.Request) (map[string]any, error) {
		return map[string]any{"app": "pocket-audiobooks", "version": Version}, nil
	}
	listens := func(r *http.Request) ([]store.Listen, error) {
		l, _, err := s.store.Listens(r.Context(), actorID(r.Context()), store.ListenFilter{Limit: -1})
		return l, err
	}
	rs.Kinds = []core.RecordKind{
		{
			Kind: "book",
			Fields: []string{"id", "title", "author", "narrator", "series", "genres[]", "duration_minutes", "listened_minutes", "sessions",
				"first_listened_at", "last_listened_at", "finished", "finished_at", "times_finished", "up_next", "up_next_added_at"},
			List: func(r *http.Request) (map[string]any, error) {
				ctx, uid := r.Context(), actorID(r.Context())
				ls, err := listens(r)
				if err != nil {
					return nil, err
				}
				fs, err := s.store.Finishes(ctx, uid, "", "")
				if err != nil {
					return nil, err
				}
				ups, err := s.store.UpNextList(ctx, uid)
				if err != nil {
					return nil, err
				}
				books := map[string]*recordBook{}
				book := func(id, title, author string) *recordBook {
					b := books[id]
					if b == nil {
						b = &recordBook{ID: id, Genres: []string{}}
						books[id] = b
					}
					if b.Title == "" {
						b.Title = title
					}
					if b.Author == "" {
						b.Author = author
					}
					return b
				}
				secs := map[string]int{}
				for _, l := range ls { // newest first
					if l.ItemID == "" {
						continue
					}
					b := book(l.ItemID, l.Title, l.Author)
					if b.Narrator == "" {
						b.Narrator = l.Narrator
					}
					if b.Series == "" {
						b.Series = l.Series
					}
					if len(b.Genres) == 0 && len(l.Genres) > 0 {
						b.Genres = l.Genres
					}
					if b.DurationMinutes == 0 && l.Duration > 0 {
						b.DurationMinutes = minutesOf(l.Duration)
					}
					secs[l.ItemID] += l.Seconds
					b.Sessions++
					if b.FirstListenedAt == "" || l.StartedAt < b.FirstListenedAt {
						b.FirstListenedAt = l.StartedAt
					}
					if last := max(l.UpdatedAt, l.StartedAt); last > b.LastListenedAt {
						b.LastListenedAt = last
					}
				}
				for id, sec := range secs {
					books[id].ListenedMinutes = minutesOf(sec)
				}
				for _, f := range fs {
					if f.ItemID == "" {
						continue
					}
					b := book(f.ItemID, f.Title, f.Author)
					b.Finished = true
					b.TimesFinished++
					if f.FinishedAt > b.FinishedAt {
						b.FinishedAt = f.FinishedAt
					}
					if b.DurationMinutes == 0 && f.Duration > 0 {
						b.DurationMinutes = minutesOf(f.Duration)
					}
				}
				for _, u := range ups {
					if u.ItemID == "" {
						continue
					}
					b := book(u.ItemID, u.Title, u.Author)
					b.UpNext, b.UpNextAddedAt = true, u.AddedAt
				}
				out := make(map[string]any, len(books))
				for id, b := range books {
					out[id] = b
				}
				return out, nil
			},
		},
		{
			Kind:   "listen",
			Fields: []string{"id", "book_id", "title", "author", "narrator", "series", "genres[]", "day", "started_at", "updated_at", "minutes", "source"},
			List: func(r *http.Request) (map[string]any, error) {
				ls, err := listens(r)
				if err != nil {
					return nil, err
				}
				out := make(map[string]any, len(ls))
				for _, l := range ls {
					g := l.Genres
					if g == nil {
						g = []string{}
					}
					out[strconv.FormatInt(l.ID, 10)] = recordListen{ID: l.ID, BookID: l.ItemID, Title: l.Title, Author: l.Author, Narrator: l.Narrator,
						Series: l.Series, Genres: g, Day: l.Day, StartedAt: l.StartedAt, UpdatedAt: l.UpdatedAt, Minutes: minutesOf(l.Seconds), Source: l.Source}
				}
				return out, nil
			},
		},
		{
			Kind:   "finish",
			Fields: []string{"id", "book_id", "title", "author", "day", "finished_at", "duration_minutes"},
			List: func(r *http.Request) (map[string]any, error) {
				fs, err := s.store.Finishes(r.Context(), actorID(r.Context()), "", "")
				if err != nil {
					return nil, err
				}
				out := make(map[string]any, len(fs))
				for _, f := range fs {
					out[strconv.FormatInt(f.ID, 10)] = recordFinish{ID: f.ID, BookID: f.ItemID, Title: f.Title, Author: f.Author, Day: f.Day,
						FinishedAt: f.FinishedAt, DurationMinutes: minutesOf(f.Duration)}
				}
				return out, nil
			},
		},
	}
	return &rs
}
