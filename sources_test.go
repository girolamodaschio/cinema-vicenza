package main

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

var refDay = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

func film(title string, original bool, times ...string) Film {
	return Film{Title: title, Showtimes: times, OriginalVersion: original}
}

func check(t *testing.T, got []Screening, err error, want []Screening) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}

func TestParseAraceli(t *testing.T) {
	raw := `<h5>Prossimamente</h5><p>Mercoled&igrave; 13 Gennaio</p>
<div class="event"><h3>Cambiare l\'acqua ai fiori</h3> <h4>Araceli FilmFest</h4>
<ul class="scheduling"><li><b>Mercoled&igrave;<br />30 Dicembre</b>18:45</li>
<li><b>Venerd&igrave;<br />1 Gennaio</b>15:30 &bull; 21:00</li></ul></div>
<div class="event"><h3>La bola negra</h3> <h4>ANTEPRIMA in Versione Originale Sottotitolata</h4>
<ul class="scheduling"><li><b>Domenica<br />3 Gennaio</b>18:00</li></ul></div>`
	got, err := parseAraceli(raw, refDay, 7)
	check(t, got, err, []Screening{
		{"2026-12-30", film("Cambiare l'acqua ai fiori", false, "18:45")},
		{"2027-01-01", film("Cambiare l'acqua ai fiori", false, "15:30", "21:00")},
		{"2027-01-03", film("La bola negra", true, "18:00")},
	})
}

func TestParseLeoneXIII(t *testing.T) {
	raw := `<p class="item_title"> SALUTE! - PRIMA VISIONE! </p><div>Trama lunga 150 minuti<br />
Domenica 03/01 ore 16.00 e ore 18.30<br />Marted&igrave;&nbsp;05/01 ore 9.00</div>
<p class="item_title">DUNE - PARTE TRE</p><p>Sabato 02/01 e domenica 03/01 ore 18.00</p>`
	got, err := parseLeoneXIII(raw, refDay, 7)
	check(t, got, err, []Screening{
		{"2027-01-03", film("SALUTE!", false, "16:00", "18:30")},
		{"2027-01-05", film("SALUTE!", false, "09:00")},
		{"2027-01-03", film("DUNE - PARTE TRE", false, "18:00")},
		{"2027-01-02", film("DUNE - PARTE TRE", false, "18:00")},
	})
}

func TestParseSpazioRoma(t *testing.T) {
	raw := `{"fields":{
"films":{"arrayValue":{"values":[{"mapValue":{"fields":{"idFilm":{"stringValue":"1"},"titolo":{"stringValue":"(O.V) Dune"},"te":{"integerValue":"1"}}}}]}},
"performances":{"arrayValue":{"values":[{"mapValue":{"fields":{"idFilm":{"stringValue":"1"},"data":{"stringValue":"2027-01-04"},"ora":{"stringValue":"18:15"},"webEnabled":{"booleanValue":true}}}}]}}}}`
	got, err := parseSpazioRoma(raw, refDay, 7)
	check(t, got, err, []Screening{{"2027-01-04", film("Dune", true, "18:15")}})
}

func TestParsersRejectUnexpectedPages(t *testing.T) {
	for _, src := range sources {
		for _, raw := range []string{"", "<html><h1>Manutenzione</h1></html>", "{}"} {
			if _, err := src.Parse(raw, refDay, 7); err == nil {
				t.Errorf("%s: expected an error for %q", src.ID, raw)
			}
		}
	}
}

func TestInferDate(t *testing.T) {
	for _, c := range []struct {
		day, month int
		want       string
	}{{31, 12, "2026-12-31"}, {2, 1, "2027-01-02"}, {29, 12, "2026-12-29"}} {
		if got, ok := inferDate(c.day, c.month, refDay); !ok || got != c.want {
			t.Errorf("%d/%d: got %s, want %s", c.day, c.month, got, c.want)
		}
	}
	if _, ok := inferDate(31, 2, refDay); ok {
		t.Error("31/02 accepted")
	}
}

func TestGroupByDayMergesFilms(t *testing.T) {
	days := groupByDay([]Screening{
		{"2026-12-30", film("Dune", false, "21:30")},
		{"2026-12-30", film("Dune", false, "15:00", "21:30")},
		{"2026-12-30", film("Dune", true, "18:15")},
	}, refDay, 2)
	want := []Film{film("Dune", false, "15:00", "21:30"), film("Dune", true, "18:15")}
	if !reflect.DeepEqual(days[0].Films, want) || days[1].Films == nil || len(days[1].Films) != 0 {
		t.Fatalf("got %+v", days)
	}
}

func TestCollectKeepsPreviousScheduleOnFailure(t *testing.T) {
	fetchRetryDelay = time.Millisecond
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bad" {
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer srv.Close()
	ok := func(string, time.Time, int) ([]Screening, error) {
		return []Screening{{"2026-12-30", film("Nuovo", false, "20:00")}}, nil
	}
	previous := map[string]CinemaSchedule{"bad": {ID: "bad", UpdatedAt: "before", Days: []DaySchedule{
		{DateISO: "2026-12-29"}, {DateISO: "2026-12-31"}}}}

	got, failed := collect([]Source{
		{ID: "bad", FetchURL: srv.URL + "/bad", Parse: ok},
		{ID: "good", FetchURL: srv.URL + "/good", Parse: ok},
	}, previous, refDay, 1, "now")

	if len(failed) != 1 || failed["bad"] == nil {
		t.Fatalf("failed = %v", failed)
	}
	if !got[0].Stale || got[0].UpdatedAt != "before" || len(got[0].Days) != 1 || got[0].Days[0].DateISO != "2026-12-31" {
		t.Errorf("bad = %+v", got[0])
	}
	if got[1].Stale || got[1].UpdatedAt != "now" || got[1].Days[0].Films[0].Title != "Nuovo" {
		t.Errorf("good = %+v", got[1])
	}
}
