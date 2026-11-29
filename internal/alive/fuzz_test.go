package alive

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// FuzzAlive: beliebige Methode, Adresse, Rumpf und Inhaltstyp. Nie ein
// Laufzeitfehler; nur die bekannten Status; 200 nur per POST und dann genau
// sieben Zeilen in fester Reihenfolge (eine Nonce kann keine Zeile
// fälschen); das Token steht nie in der Antwort; das gemerkte
// bark_failed_at liegt nie in der Zukunft und ist nie negativ.
func FuzzAlive(f *testing.F) {
	for _, s := range []struct{ method, query, body, ctype string }{
		{"POST", "", "token=" + watcherToken + "&nonce=abc", "application/x-www-form-urlencoded"},
		{"POST", "", "token=" + watcherToken + "&nonce=a%0Aok%3D0&bark_failed_at=1e30", "application/x-www-form-urlencoded"},
		{"POST", "", "token=" + watcherToken + "&bark_failed_at=-9223372036854775808", "application/x-www-form-urlencoded"},
		{"POST", "", "token[]=" + watcherToken + "&nonce[]=x&bark_failed_at[x]=1", "application/x-www-form-urlencoded"},
		{"GET", "token=" + watcherToken, "", ""},
		{"POST", "", "--x\r\nContent-Disposition: form-data; name=\"token\"\r\n\r\n" + watcherToken + "\r\n--x--\r\n", "multipart/form-data; boundary=x"},
		{"PUT", "", "token=" + watcherToken, "application/x-www-form-urlencoded"},
		{"POST", "", "token=%ff%fe&nonce=%00", "application/x-www-form-urlencoded"},
	} {
		f.Add(s.method, s.query, s.body, s.ctype)
	}
	b := newBench(f)
	lines := []string{"ok", "nonce", "stored", "box_age_s", "cron_age_s", "cron_configured", "nas_send_failed"}
	f.Fuzz(func(t *testing.T, method, query, body, ctype string) {
		b.t = t
		switch method {
		case "GET", "POST", "HEAD", "PUT":
		default:
			method = "POST"
		}
		r := httptest.NewRequest(http.MethodPost, "/api/alive.php", strings.NewReader(body))
		r.Method = method
		r.URL.RawQuery = query
		r.Header.Set("Content-Type", ctype)
		rec := httptest.NewRecorder()
		b.h(rec, r)
		out := rec.Body.String()
		switch rec.Code {
		case 200:
			if method != "POST" {
				t.Fatalf("200 für %s", method)
			}
			got := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
			if len(got) != len(lines) || !strings.HasSuffix(out, "\n") {
				t.Fatalf("Zeilen: %q", out)
			}
			for i, l := range got {
				if name, _, _ := strings.Cut(l, "="); name != lines[i] {
					t.Fatalf("Zeile %d: %q", i, l)
				}
			}
		case 403:
			if out != "FORBIDDEN" {
				t.Fatalf("403 mit %q", out)
			}
		case 400, 413:
		default:
			t.Fatalf("Status %d", rec.Code)
		}
		if strings.Contains(out, watcherToken) {
			t.Fatalf("Token in der Antwort: %q", out)
		}
		if ow := b.c.Store.Runtime().Watcher; ow != nil && (ow.BarkFailedAt < 0 || ow.BarkFailedAt > b.clk.Now().Unix()) {
			t.Fatalf("bark_failed_at %d", ow.BarkFailedAt)
		}
	})
}
