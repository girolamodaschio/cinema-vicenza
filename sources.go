package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Source is a cinema whose schedule can be fetched and parsed. Parse returns
// the screenings found in the downloaded document; it may include dates
// outside the requested range, which are discarded by the caller.
type Source struct {
	ID       string
	Name     string
	PageURL  string // public page shown to readers
	FetchURL string // document actually downloaded
	Parse    func(raw string, from time.Time, days int) ([]Screening, error)
}

// Screening is a film shown at a cinema on a given day.
type Screening struct {
	DateISO string
	Film    Film
}

var sources = []Source{
	{
		ID:       "odeon",
		Name:     "Cinema Odeon Vicenza",
		PageURL:  showtimesURL,
		FetchURL: showtimesURL,
		Parse:    parseOdeon,
	},
	{
		ID:      "spazio-roma",
		Name:    "Cinema Spazio Roma",
		PageURL: "https://www.spazio-roma.it/cinema/",
		// The site is a JavaScript app: this is the public document its
		// schedule page reads for every visitor.
		FetchURL: "https://firestore.googleapis.com/v1/projects/spazio-roma-prod/databases/(default)/documents/webticCatalog/current",
		Parse:    parseSpazioRoma,
	},
	{
		ID:       "patronato-leone-xiii",
		Name:     "Cinema Patronato Leone XIII",
		PageURL:  "https://www.patronatoleone13.org/cinema/",
		FetchURL: "https://www.patronatoleone13.org/cinema/",
		Parse:    parseLeoneXIII,
	},
	{
		ID:       "araceli",
		Name:     "Cinema Araceli",
		PageURL:  "https://www.araceli.it/cinema/",
		FetchURL: "https://www.araceli.it/cinema/",
		Parse:    parseAraceli,
	},
}

const isoDate = "2006-01-02"

var (
	anyTimeRe = regexp.MustCompile(`\b([01]?\d|2[0-3])[:.]([0-5]\d)\b`)
	spacesRe  = regexp.MustCompile(`[\s\x{a0}]+`)
	// originalTextRe matches the ways the sites mark original-version
	// screenings in titles and notes: "v. o.", "V.O.", "(O.V.)", "(O.V)"...
	originalTextRe = regexp.MustCompile(`(?i)\bv\.\s?o\.|\bo\.\s?v\b|(versione|lingua) originale`)
)

func collapseSpaces(s string) string {
	return strings.TrimSpace(spacesRe.ReplaceAllString(s, " "))
}

func plainText(fragment string) string {
	return collapseSpaces(strings.ReplaceAll(htmlToText(fragment), "@@TITLE@@", " "))
}

// findTimes returns the times in s, normalized to HH:MM.
func findTimes(s string) []string {
	var times []string
	for _, m := range anyTimeRe.FindAllStringSubmatch(s, -1) {
		hour, _ := strconv.Atoi(m[1])
		times = append(times, fmt.Sprintf("%02d:%s", hour, m[2]))
	}
	return times
}

// inferDate turns a day and month without a year into the date closest to
// the reference day, so that "2 Gennaio" read in December is next year's.
func inferDate(day, month int, ref time.Time) (string, bool) {
	base := time.Date(ref.Year(), ref.Month(), ref.Day(), 0, 0, 0, 0, time.UTC)
	var best time.Time
	for year := ref.Year() - 1; year <= ref.Year()+1; year++ {
		d := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
		if d.Day() != day || int(d.Month()) != month {
			continue // e.g. 31/02
		}
		if best.IsZero() || d.Sub(base).Abs() < best.Sub(base).Abs() {
			best = d
		}
	}
	return best.Format(isoDate), !best.IsZero()
}

func monthNumber(name string) int {
	for i, m := range monthNames {
		if i > 0 && strings.EqualFold(m, name) {
			return i
		}
	}
	return 0
}

func parseOdeon(raw string, from time.Time, days int) ([]Screening, error) {
	text := htmlToText(raw)
	if !dateRe.MatchString(text) {
		return nil, errors.New("nessuna data trovata nella pagina")
	}
	var out []Screening
	for i := 0; i < days; i++ {
		day := from.AddDate(0, 0, i)
		for _, f := range extractFilmData(text, italianDateString(day)) {
			out = append(out, Screening{day.Format(isoDate), f})
		}
	}
	return out, nil
}

var (
	araceliTitleRe    = regexp.MustCompile(`(?is)<h3>(.*?)</h3>`)
	araceliNoteRe     = regexp.MustCompile(`(?is)</h3>\s*<h4>(.*?)</h4>`)
	araceliScheduleRe = regexp.MustCompile(`(?is)<ul class="scheduling">(.*?)</ul>`)
	araceliShowRe     = regexp.MustCompile(`(?is)<li>\s*<b>(.*?)</b>(.*?)</li>`)
	dayMonthRe        = regexp.MustCompile(`(?i)(\d{1,2})\s+(` + strings.Join(monthNames[1:], "|") + `)`)
)

// parseAraceli reads one <div class="event"> per film, each with a list like
// <li><b>Venerdì<br />1 Gennaio</b>15:30 • 21:00</li>.
func parseAraceli(raw string, from time.Time, _ int) ([]Screening, error) {
	var out []Screening
	for _, block := range strings.Split(raw, `<div class="event">`)[1:] {
		title := araceliTitleRe.FindStringSubmatch(block)
		schedule := araceliScheduleRe.FindStringSubmatch(block)
		if title == nil || schedule == nil {
			continue
		}
		note := ""
		if m := araceliNoteRe.FindStringSubmatch(block); m != nil {
			note = plainText(m[1])
		}
		// The site prints apostrophes with a stray backslash ("L\'ultimo").
		name := strings.ReplaceAll(plainText(title[1]), `\'`, "'")
		for _, show := range araceliShowRe.FindAllStringSubmatch(schedule[1], -1) {
			dm := dayMonthRe.FindStringSubmatch(plainText(show[1]))
			if dm == nil {
				continue
			}
			day, _ := strconv.Atoi(dm[1])
			date, ok := inferDate(day, monthNumber(dm[2]), from)
			if !ok {
				continue
			}
			out = append(out, Screening{date, Film{
				Title:           name,
				Showtimes:       findTimes(plainText(show[2])),
				OriginalVersion: originalTextRe.MatchString(name + " " + note),
			}})
		}
	}
	if len(out) == 0 {
		return nil, errors.New("nessuna proiezione trovata nella pagina")
	}
	return out, nil
}

var (
	leoneTitleRe    = regexp.MustCompile(`(?is)^[^>]*>(.*?)</p>`)
	leoneSuffixRe   = regexp.MustCompile(`(?i)\s*-\s*(in\s+)?prima visione\s*!*\s*$`)
	leoneWeekdayRe  = regexp.MustCompile(`(?i)\b(luned|marted|mercoled|gioved|venerd|sabato|domenica)`)
	leoneDayMonthRe = regexp.MustCompile(`\b(\d{1,2})/(\d{1,2})\b`)
)

// parseLeoneXIII reads hand-written articles whose showtimes are lines such
// as "Domenica 03/01 ore 16.00 e ore 18.30".
func parseLeoneXIII(raw string, from time.Time, _ int) ([]Screening, error) {
	var out []Screening
	for _, block := range strings.Split(raw, `class="item_title"`)[1:] {
		m := leoneTitleRe.FindStringSubmatch(block)
		if m == nil {
			continue
		}
		title := leoneSuffixRe.ReplaceAllString(plainText(m[1]), "")
		for _, line := range strings.Split(htmlToText(block[len(m[0]):]), "\n") {
			line = collapseSpaces(line)
			if !leoneWeekdayRe.MatchString(line) || !anyTimeRe.MatchString(line) {
				continue
			}
			dates := leoneDayMonthRe.FindAllStringSubmatchIndex(line, -1)
			// Walk backwards so that dates sharing the same times ("Sabato
			// 02/01 e domenica 03/01 ore 18.00") take those that follow.
			var times []string
			end := len(line)
			for i := len(dates) - 1; i >= 0; i-- {
				d := dates[i]
				if own := findTimes(line[d[1]:end]); len(own) > 0 {
					times = own
				}
				end = d[0]
				day, _ := strconv.Atoi(line[d[2]:d[3]])
				month, _ := strconv.Atoi(line[d[4]:d[5]])
				date, ok := inferDate(day, month, from)
				if !ok || len(times) == 0 {
					continue
				}
				out = append(out, Screening{date, Film{
					Title:           title,
					Showtimes:       times,
					OriginalVersion: originalTextRe.MatchString(title + " " + line),
				}})
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("nessuna proiezione trovata nella pagina")
	}
	return out, nil
}

var romaOriginalPrefixRe = regexp.MustCompile(`(?i)^\(\s*(o\.?\s?v\.?|v\.?\s?o\.?)\s*\)\s*`)

// parseSpazioRoma reads the Firestore document behind the site's schedule.
func parseSpazioRoma(raw string, _ time.Time, _ int) ([]Screening, error) {
	type value struct {
		StringValue string `json:"stringValue"`
	}
	type list struct {
		ArrayValue struct {
			Values []struct {
				MapValue struct {
					Fields map[string]value `json:"fields"`
				} `json:"mapValue"`
			} `json:"values"`
		} `json:"arrayValue"`
	}
	var doc struct {
		Fields struct {
			Films        list `json:"films"`
			Performances list `json:"performances"`
		} `json:"fields"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return nil, fmt.Errorf("JSON non valido: %w", err)
	}

	titles := map[string]string{}
	for _, v := range doc.Fields.Films.ArrayValue.Values {
		f := v.MapValue.Fields
		titles[f["idFilm"].StringValue] = collapseSpaces(html.UnescapeString(f["titolo"].StringValue))
	}

	var out []Screening
	for _, v := range doc.Fields.Performances.ArrayValue.Values {
		p := v.MapValue.Fields
		date := p["data"].StringValue
		title := titles[p["idFilm"].StringValue]
		times := findTimes(p["ora"].StringValue)
		if _, err := time.Parse(isoDate, date); err != nil || title == "" || len(times) == 0 {
			return nil, fmt.Errorf("spettacolo in formato inatteso: %v", p)
		}
		original := originalTextRe.MatchString(title) || romaOriginalPrefixRe.MatchString(title)
		out = append(out, Screening{date, Film{
			Title:           romaOriginalPrefixRe.ReplaceAllString(title, ""),
			Showtimes:       times,
			OriginalVersion: original,
		}})
	}
	if len(out) == 0 {
		return nil, errors.New("nessuna proiezione trovata nel catalogo")
	}
	return out, nil
}

// groupByDay arranges screenings into one DaySchedule per requested day,
// merging the showtimes of the same film and dropping duplicates.
func groupByDay(screenings []Screening, from time.Time, numDays int) []DaySchedule {
	days := make([]DaySchedule, 0, numDays)
	for i := 0; i < numDays; i++ {
		date := from.AddDate(0, 0, i)
		day := DaySchedule{Date: italianDateString(date), DateISO: date.Format(isoDate), Films: []Film{}}
		index := map[string]int{}
		for _, s := range screenings {
			if s.DateISO != day.DateISO {
				continue
			}
			key := fmt.Sprintf("%s|%t|%t", strings.ToLower(s.Film.Title), s.Film.OriginalVersion, s.Film.OutdoorScreening)
			pos, ok := index[key]
			if !ok {
				pos = len(day.Films)
				index[key] = pos
				film := s.Film
				film.Showtimes = []string{}
				day.Films = append(day.Films, film)
			}
			day.Films[pos].Showtimes = mergeTimes(day.Films[pos].Showtimes, s.Film.Showtimes)
		}
		sortFilms(day.Films)
		days = append(days, day)
	}
	return days
}

func mergeTimes(a, b []string) []string {
	for _, t := range b {
		found := false
		for _, existing := range a {
			found = found || existing == t
		}
		if !found {
			a = append(a, t)
		}
	}
	sort.Strings(a)
	return a
}
