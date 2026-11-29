package mutelink

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// agentFragments: jedes Stück des Ausdrucks für Vorschau-Abrufer in
// api/mute.php (Zeilen 48–50), so eingebettet, wie es in einer Kennung
// vorkommt.
var agentFragments = []string{
	"facebookexternalhit/1.1", "Facebot", "Twitterbot/1.0", "WhatsApp/2.23.20 A", "TelegramBot (like TwitterBot)",
	"Slackbot-LinkExpanding 1.0", "Discordbot/2.0", "LinkedInBot/1.0", "SkypeUriPreview Preview/0.5",
	"Signal-Desktop/7.1", "BingPreview/1.0b", "Embedly/0.2", "Microsoft Office/16.0 (ms-office; MSOffice 16)",
	"SafeLinks/1.0", "LinkPreview/2", "SomeCrawler/3", "Spider/1", "Irgendwas bot/1.0", "Mozilla/5.0 (compatible; bot)",
}

// mixedCase schreibt jedes zweite Zeichen groß.
func mixedCase(s string) string {
	b := []byte(s)
	for i := range b {
		if i%2 == 0 && 'a' <= b[i] && b[i] <= 'z' {
			b[i] -= 'a' - 'A'
		}
	}
	return string(b)
}

func TestPreviewDetection(t *testing.T) {
	req := func(method string, hdr map[string]string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/mute.php?t=annatoken001&state=on", nil)
		r.Method = method
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		return r
	}
	cases := []struct {
		name   string
		method string
		hdr    map[string]string
		want   bool
	}{
		{"GET ohne alles", http.MethodGet, nil, false},
		{"POST ohne alles", http.MethodPost, nil, false},
		{"HEAD", http.MethodHead, nil, true},
		{"PUT", http.MethodPut, nil, true},
		{"DELETE", http.MethodDelete, nil, true},
		{"OPTIONS", http.MethodOptions, nil, true},
		{"PATCH", http.MethodPatch, nil, true},
		{"get klein (PHP vergleicht genau)", "get", nil, true},
		{"iOS-Kurzbefehl", http.MethodGet, map[string]string{"User-Agent": "Shortcuts/1 CFNetwork/1410 Darwin/22.6.0"}, false},
		{"Kurzbefehl im Hintergrund", http.MethodGet, map[string]string{"User-Agent": "BackgroundShortcutRunner/2607.1 CFNetwork/1568.300.101 Darwin/24.2.0"}, false},
		{"Safari", http.MethodGet, map[string]string{"User-Agent": "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1"}, false},
		{"curl", http.MethodGet, map[string]string{"User-Agent": "curl/8.5.0"}, false},
		{"robotic ist kein bot", http.MethodGet, map[string]string{"User-Agent": "robotic/1"}, false},
		{"abbot ist kein bot", http.MethodGet, map[string]string{"User-Agent": "abbot"}, false},
		{"Robot/ endet auf bot/", http.MethodGet, map[string]string{"User-Agent": "Robot/1.0"}, true},
		// Groß/Klein nur für ASCII (PHP: preg_match /i ohne /u) – ein langes s
		// oder das Kelvin-Zeichen ist kein s bzw. k.
		{"langes s", http.MethodGet, map[string]string{"User-Agent": string(rune(0x017f)) + "ignal"}, false},
		{"Kelvin-Zeichen", http.MethodGet, map[string]string{"User-Agent": "slac" + string(rune(0x212a)) + "botx"}, false},
		{"ungültiges UTF-8 um bot", http.MethodGet, map[string]string{"User-Agent": "\xff bot \xfe"}, true},
		{"Sec-Purpose prefetch", http.MethodGet, map[string]string{"Sec-Purpose": "prefetch"}, true},
		{"Sec-Purpose prefetch;prerender", http.MethodGet, map[string]string{"Sec-Purpose": "prefetch;prerender"}, true},
		{"Sec-Purpose PRERENDER", http.MethodGet, map[string]string{"Sec-Purpose": "PRERENDER"}, true},
		{"Sec-Purpose anderes", http.MethodGet, map[string]string{"Sec-Purpose": "none"}, false},
		{"Purpose prefetch", http.MethodGet, map[string]string{"Purpose": "prefetch"}, true},
		{"Purpose Preview", http.MethodGet, map[string]string{"Purpose": "Preview"}, true},
		{"X-Purpose preview", http.MethodGet, map[string]string{"X-Purpose": "preview"}, true},
		{"X-Purpose prerender", http.MethodGet, map[string]string{"X-Purpose": "prerender"}, true},
		{"X-Moz prefetch", http.MethodGet, map[string]string{"X-Moz": "prefetch"}, true},
		{"X-Moz preview per POST", http.MethodPost, map[string]string{"X-Moz": "PREVIEW"}, true},
	}
	for _, frag := range agentFragments {
		for _, v := range []string{strings.ToLower(frag), strings.ToUpper(frag), mixedCase(strings.ToLower(frag))} {
			cases = append(cases, struct {
				name   string
				method string
				hdr    map[string]string
				want   bool
			}{"Kennung " + v, http.MethodGet, map[string]string{"User-Agent": "Mozilla/5.0 (X11) " + v}, true})
			cases = append(cases, struct {
				name   string
				method string
				hdr    map[string]string
				want   bool
			}{"Kennung per POST " + v, http.MethodPost, map[string]string{"User-Agent": v}, true})
		}
	}
	for _, tc := range cases {
		if got := isPreview(req(tc.method, tc.hdr)); got != tc.want {
			t.Errorf("%s: isPreview = %v, erwartet %v", tc.name, got, tc.want)
		}
	}
	// Mehrere Kopfzeilen derselben Art: jede zählt.
	r := req(http.MethodGet, nil)
	r.Header.Add("Sec-Purpose", "none")
	r.Header.Add("Sec-Purpose", "prefetch")
	if !isPreview(r) {
		t.Error("zweite Sec-Purpose-Zeile übersehen")
	}
	r = req(http.MethodGet, nil)
	r.Header.Add("User-Agent", "Shortcuts/1")
	r.Header.Add("User-Agent", "WhatsApp/2")
	if !isPreview(r) {
		t.Error("zweite User-Agent-Zeile übersehen")
	}
}

func TestWantsHTML(t *testing.T) {
	cases := []struct {
		name   string
		method string
		hdr    map[string]string
		want   bool
	}{
		{"Accept eines Browsers", http.MethodGet, browser, true},
		{"Accept groß", http.MethodGet, map[string]string{"Accept": "TEXT/HTML"}, true},
		{"Accept irgendwo text/html", http.MethodGet, map[string]string{"Accept": "application/json, Text/Html;q=0.1"}, true},
		{"Accept */*", http.MethodGet, map[string]string{"Accept": "*/*"}, false},
		{"ohne Accept", http.MethodGet, nil, false},
		{"Sec-Fetch-Dest document", http.MethodGet, map[string]string{"Sec-Fetch-Dest": "document"}, true},
		{"Sec-Fetch-Dest Document (PHP vergleicht genau)", http.MethodGet, map[string]string{"Sec-Fetch-Dest": "Document"}, false},
		{"Sec-Fetch-Dest empty", http.MethodGet, map[string]string{"Sec-Fetch-Dest": "empty"}, false},
		{"Sec-Fetch-Dest iframe", http.MethodGet, map[string]string{"Sec-Fetch-Dest": "iframe"}, false},
		{"POST mit Accept text/html", http.MethodPost, browser, false},
		{"POST mit Sec-Fetch-Dest document", http.MethodPost, map[string]string{"Sec-Fetch-Dest": "document"}, false},
		{"HEAD mit Accept text/html", http.MethodHead, browser, false},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodGet, "/api/mute.php", nil)
		r.Method = tc.method
		for k, v := range tc.hdr {
			r.Header.Set(k, v)
		}
		if got := wantsHTML(r); got != tc.want {
			t.Errorf("%s: wantsHTML = %v, erwartet %v", tc.name, got, tc.want)
		}
	}
}
