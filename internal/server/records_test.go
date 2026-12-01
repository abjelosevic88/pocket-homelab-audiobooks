package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/abjelosevic88/pocket-homelab-audiobooks/internal/store"
	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

// recordsServer starts Audiobooks behind a fake Core whose pcx_<who>_<records|export>
// tokens are links acting for <who>@example.com with pocket:records or move:export.
func recordsServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	coreSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/auth/introspect" {
			io.WriteString(w, `{}`)
			return
		}
		var in struct {
			Token string `json:"token"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		parts := strings.SplitN(strings.TrimPrefix(in.Token, "pcx_"), "_", 2)
		if len(parts) != 2 {
			io.WriteString(w, `{"active":false}`)
			return
		}
		scope := map[string]string{"records": core.ScopeRecords, "export": core.ScopeMoveExport}[parts[1]]
		email := parts[0] + "@example.com"
		fmt.Fprintf(w, `{"active":true,"kind":"delegated","scope":%q,"audience":"audiobooks","user":{"id":1,"sub":%q,"email":%q,"name":%q,"role":"member"},"app":{"id":9,"slug":"insights","name":"Pocket Insights"}}`, scope, email, email, parts[0])
	}))
	t.Cleanup(coreSrv.Close)
	abs, _ := newFakeABS(t)
	cfg := testConfig(t.TempDir())
	cfg.ABSURL = abs.URL
	cfg.CoreURL = coreSrv.URL
	st := openTestStore(t, cfg)
	s := New(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	if err := s.loadSecretKey(); err != nil {
		t.Fatal(err)
	}
	return s, s.Router()
}

// seedListening gives a person demo listening: two sessions of one book
// (finished), one of another, and a book lined up next.
func seedListening(t *testing.T, s *Server, uid int64, tag string) {
	t.Helper()
	ctx := context.Background()
	for _, l := range []store.Listen{
		{ItemID: "li-" + tag + "-1", LibraryID: "lib-PRIVATE", Title: tag + " The Hobbit", Author: "J. R. R. Tolkien", Narrator: "Andy Serkis", Series: "Middle-earth", Genres: []string{"Fantasy", "Classic"},
			Duration: 36000, StartedAt: "2026-11-01T20:00:00Z", UpdatedAt: "2026-11-01T21:00:00Z", Seconds: 3600, StartPos: 0, EndPos: 3600, Device: "SECRET-DEVICE-" + tag, ABSID: "sess-PRIVATE-" + tag},
		{ItemID: "li-" + tag + "-1", Title: tag + " The Hobbit", Author: "J. R. R. Tolkien", Duration: 36000, StartedAt: "2026-11-02T20:00:00Z", UpdatedAt: "2026-11-02T20:30:00Z", Seconds: 1830, Source: "native"},
		{ItemID: "li-" + tag + "-2", Title: tag + " Dune", Author: "Frank Herbert", Duration: 75600, StartedAt: "2026-11-03T07:00:00Z", UpdatedAt: "2026-11-03T07:45:00Z", Seconds: 2700},
	} {
		if _, err := s.store.UpsertListen(ctx, uid, &l); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.store.AddFinish(ctx, uid, &store.Finish{ItemID: "li-" + tag + "-1", Title: tag + " The Hobbit", Author: "J. R. R. Tolkien", Duration: 36000, FinishedAt: "2026-11-02T20:30:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.AddUpNext(ctx, uid, &store.UpNext{ItemID: "li-" + tag + "-3", Title: tag + " Neuromancer", Author: "William Gibson"}, false); err != nil {
		t.Fatal(err)
	}
}

// The records route (pocket:records) sends the person's books, sessions and
// finished books, cut down to the listed fields, and nothing of anyone else.
func TestRecordsContract(t *testing.T) {
	s, h := recordsServer(t)
	alice, bob := addPerson(t, s, "alice@example.com", "keyA"), addPerson(t, s, "bob@example.com", "keyB")
	seedListening(t, s, alice.u.ID, "Alice")
	seedListening(t, s, bob.u.ID, "Bob")

	w := moveCall(t, h, "pcx_alice_records", "GET", core.RecordsPath, "")
	if w.Code != 200 {
		t.Fatalf("records → %d %s", w.Code, w.Body)
	}
	body := w.Body.String()
	if p := os.Getenv("RECORDS_FIXTURE"); p != "" { // the Insights fixture, from this demo data
		if err := os.WriteFile(p, w.Body.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var out core.RecordList
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Format != "pocket-records/1" || !out.Filtered || !out.Full || out.Meta["schema_version"] != "1" || out.Meta["app"] != "pocket-audiobooks" {
		t.Fatalf("answer %s", body)
	}
	paths, count := map[string]map[string]bool{}, map[string]int{}
	for _, c := range out.Changes {
		count[c.Kind]++
		if paths[c.Kind] == nil {
			paths[c.Kind] = map[string]bool{}
		}
		for _, p := range core.RecordPaths(c.Record) {
			paths[c.Kind][p] = true
		}
	}
	if count["book"] != 3 || count["listen"] != 3 || count["finish"] != 1 {
		t.Fatalf("counts %v", count)
	}
	for _, k := range s.recordsRoute().Kinds {
		for _, f := range k.Fields {
			if !paths[k.Kind][f] {
				t.Errorf("%s: listed field %s in no record", k.Kind, f)
			}
		}
	}
	if strings.Contains(body, "Bob") {
		t.Errorf("another person's listening leaked: %s", body)
	}
	for _, private := range []string{"SECRET-DEVICE", "sess-PRIVATE", "lib-PRIVATE", "start_pos", "end_pos", "device", "abs_id"} {
		if strings.Contains(body, private) {
			t.Errorf("%q in the answer", private)
		}
	}
	var book map[string]any
	for _, c := range out.Changes {
		if c.Kind == "book" && c.ID == "li-Alice-1" {
			book = c.Record.(map[string]any)
		}
	}
	if book["listened_minutes"] != 90.5 || book["sessions"] != float64(2) || book["finished"] != true || book["duration_minutes"] != float64(600) {
		t.Errorf("book %v", book)
	}

	// pocket:records reaches the route and nothing else; move:export does not reach it
	for _, c := range []struct {
		tok, method, path string
		want              int
	}{
		{"pcx_alice_records", "GET", "/api/v1/export.json", 403},
		{"pcx_alice_records", "GET", core.PortablePath, 403},
		{"pcx_alice_records", "GET", "/api/v1/history", 403},
		{"pcx_alice_records", "POST", core.RecordsPath, 405}, // GET only
		{"pcx_alice_export", "GET", core.RecordsPath, 403},
		{"pcx_alice_export", "GET", "/api/v1/export.json", 200},
	} {
		if w := moveCall(t, h, c.tok, c.method, c.path, ""); w.Code != c.want {
			t.Errorf("%s %s %s → %d, want %d", c.tok, c.method, c.path, w.Code, c.want)
		}
	}
}
