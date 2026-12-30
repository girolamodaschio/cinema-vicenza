package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFetchHTMLRetriesUntilSuccess(t *testing.T) {
	fetchRetryDelay = time.Millisecond
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls < 3 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()

	body, err := fetchHTML(srv.URL)
	if err != nil || body != "ok" || calls != 3 {
		t.Fatalf("body=%q err=%v calls=%d", body, err, calls)
	}
}

func TestFetchHTMLReportsBlockDetails(t *testing.T) {
	fetchRetryDelay = time.Millisecond
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Sg-Captcha", "challenge")
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	_, err := fetchHTML(srv.URL)
	if err == nil || !strings.Contains(err.Error(), "202") || !strings.Contains(err.Error(), "challenge") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestExtractFilmData(t *testing.T) {
	text := htmlToText(`<h2>Naza</h2><p>giovedì 8 Ottobre 2026</p><p>17:00 18:30</p><p>venerdì 9 Ottobre 2026</p><p>20:30</p>`)
	films := extractFilmData(text, "giovedì 8 Ottobre 2026")
	if len(films) != 1 || films[0].Title != "Naza" || strings.Join(films[0].Showtimes, ",") != "17:00,18:30" {
		t.Fatalf("unexpected films: %+v", films)
	}
}

func TestOriginalVersionIgnoresLegend(t *testing.T) {
	const legend = `<div><span>✱</span> Proiezione in lingua originale.</div>`
	text := htmlToText(`<h3>Coward</h3><span>mercoledì 30 Dicembre 2026</span><li><a>16:15<span> ✱</span></a></li>` + legend +
		`<span>giovedì 31 Dicembre 2026</span><li><a>18:00</a></li>` + legend)
	for date, want := range map[string]bool{"mercoledì 30 Dicembre 2026": true, "giovedì 31 Dicembre 2026": false} {
		films := extractFilmData(text, date)
		if len(films) != 1 || films[0].OriginalVersion != want {
			t.Errorf("%s: want original=%v, got %+v", date, want, films)
		}
	}
}
