// Fetches the schedules of the cinemas in Vicenza listed in sources.go and
// prints them to the screen; optionally exports them to JSON and/or a static
// HTML page, useful for publishing e.g. via GitHub Actions + GitHub Pages.
//
// Usage:
//
//	go run .                          (today)
//	go run . -date 25-07-2026         (specific date)
//	go run . -week                    (next 7 days)
//	go run . -week -out docs/programmazione.json \
//	    -all docs/cinema-vicenza.json -html docs/index.html
//
// If a cinema can't be read, its last published schedule is kept, the other
// cinemas are still exported and the exit status is 1.
//
// No external dependencies: standard library only.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"html"
	"html/template"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const showtimesURL = "https://www.odeonline.it/programmazione/"
const publicSiteURL = "https://girolamodaschio.github.io/cinema-vicenza/"

// weekdayNames and monthNames stay in Italian: the source site publishes
// dates in Italian (e.g. "venerdì 24 Luglio 2026"), so these are the exact
// words needed to match and display them.
var weekdayNames = []string{"domenica", "lunedì", "martedì", "mercoledì", "giovedì", "venerdì", "sabato"}
var monthNames = []string{"", "Gennaio", "Febbraio", "Marzo", "Aprile", "Maggio", "Giugno",
	"Luglio", "Agosto", "Settembre", "Ottobre", "Novembre", "Dicembre"}

// italianDateString returns the date in the format used by the site,
// e.g. "venerdì 24 Luglio 2026".
func italianDateString(t time.Time) string {
	return fmt.Sprintf("%s %d %s %d", weekdayNames[int(t.Weekday())], t.Day(), monthNames[int(t.Month())], t.Year())
}

// italianDateShort returns a compact date without the weekday, used for
// titles/meta tags (e.g. "24 Luglio").
func italianDateShort(t time.Time) string {
	return fmt.Sprintf("%d %s", t.Day(), monthNames[int(t.Month())])
}

const (
	fetchAttempts = 4
	fetchTimeout  = 60 * time.Second
)

// fetchRetryDelay is the wait before the second attempt; it doubles after
// each further failure. It is a variable so tests can shorten it.
var fetchRetryDelay = 15 * time.Second

// fetchHTML downloads a page, retrying because the site often times out or
// answers with a temporary error.
func fetchHTML(url string) (string, error) {
	client := &http.Client{Timeout: fetchTimeout}
	delay := fetchRetryDelay
	var err error
	for attempt := 1; attempt <= fetchAttempts; attempt++ {
		var body string
		if body, err = fetchOnce(client, url); err == nil {
			return body, nil
		}
		fmt.Fprintf(os.Stderr, "Tentativo %d/%d fallito (%s): %v\n", attempt, fetchAttempts, url, err)
		if attempt < fetchAttempts {
			time.Sleep(delay)
			delay *= 2
		}
	}
	return "", err
}

func fetchOnce(client *http.Client, url string) (string, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return "", err
	}
	// Identify honestly as a script: the site rejects requests that claim to
	// be a browser but don't behave like one, and Go's default User-Agent.
	req.Header.Set("User-Agent", "schedule-fetcher/1.0")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "it-IT,it;q=0.9,en;q=0.8")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		// Headers and the start of the body tell an anti-bot challenge apart
		// from an ordinary server error.
		snippet := strings.Join(strings.Fields(string(body)), " ")
		if r := []rune(snippet); len(r) > 300 {
			snippet = string(r[:300])
		}
		return "", fmt.Errorf("site responded with HTTP status %d (server=%q, sg-captcha=%q, cf-mitigated=%q, body=%q)",
			resp.StatusCode, resp.Header.Get("Server"), resp.Header.Get("Sg-Captcha"),
			resp.Header.Get("Cf-Mitigated"), snippet)
	}
	return string(body), nil
}

// htmlToText converts raw HTML into plain text, inserting a special marker
// "@@TITLE@@" before every heading (h1-h6 tag), so the page can be split
// into blocks, one per film, independently of the CSS classes used by the
// site's theme.
func htmlToText(raw string) string {
	reScript := regexp.MustCompile(`(?is)<script.*?</script>`)
	raw = reScript.ReplaceAllString(raw, "")
	reStyle := regexp.MustCompile(`(?is)<style.*?</style>`)
	raw = reStyle.ReplaceAllString(raw, "")

	// The category filter menu sits right before the first film, whose own
	// category would otherwise be confused with the menu entries.
	reFilter := regexp.MustCompile(`(?is)<span class="filter__item-label">.*?</span>`)
	raw = reFilter.ReplaceAllString(raw, "")

	reHeadOpen := regexp.MustCompile(`(?i)<h[1-6][^>]*>`)
	raw = reHeadOpen.ReplaceAllString(raw, "\n@@TITLE@@")
	reHeadClose := regexp.MustCompile(`(?i)</h[1-6]>`)
	raw = reHeadClose.ReplaceAllString(raw, "\n")

	reBlock := regexp.MustCompile(`(?i)</p>|</div>|</li>|<br\s*/?>|</tr>`)
	raw = reBlock.ReplaceAllString(raw, "\n")

	reTags := regexp.MustCompile(`<[^>]+>`)
	raw = reTags.ReplaceAllString(raw, "")

	return html.UnescapeString(raw)
}

// Film represents one screening found for the requested date.
type Film struct {
	Title            string   `json:"title"`
	Showtimes        []string `json:"showtimes"`
	OriginalVersion  bool     `json:"original_version"`
	OutdoorScreening bool     `json:"outdoor_screening"`
}

// DaySchedule groups the films of a single day, used for the JSON/HTML
// export.
type DaySchedule struct {
	Date    string `json:"date"`
	DateISO string `json:"date_iso"`
	Films   []Film `json:"films"`
}

// AllSchedules is the structure exported to JSON for all the cinemas.
type AllSchedules struct {
	UpdatedAt string           `json:"updated_at"`
	Cinemas   []CinemaSchedule `json:"cinemas"`
}

// CinemaSchedule is the schedule of one cinema. Stale means the last update
// failed and Days comes from an earlier run (see UpdatedAt).
type CinemaSchedule struct {
	ID        string        `json:"id"`
	Name      string        `json:"name"`
	URL       string        `json:"url"`
	UpdatedAt string        `json:"updated_at"`
	Stale     bool          `json:"stale"`
	Days      []DaySchedule `json:"days"`
}

// Schedule is the original single-cinema (Odeon) JSON structure, kept
// unchanged for existing consumers.
type Schedule struct {
	Cinema    string        `json:"cinema"`
	UpdatedAt string        `json:"updated_at"`
	Days      []DaySchedule `json:"days"`
}

// dateRe matches Italian date strings as published on the site (e.g. "venerdì
// 24 Luglio 2026"): the day/month names must stay Italian since they're the
// literal words used by the source site.
var dateRe = regexp.MustCompile(
	`(?i)(domenica|lunedì|martedì|mercoledì|giovedì|venerdì|sabato)\s+(\d{1,2})\s+` +
		`(Gennaio|Febbraio|Marzo|Aprile|Maggio|Giugno|Luglio|Agosto|Settembre|Ottobre|Novembre|Dicembre)\s+(\d{4})`)

// extractFilmData scans the plain text for the given target date and
// returns the films screening that day.
func extractFilmData(text, targetDate string) []Film {
	blocks := strings.Split(text, "@@TITLE@@")

	timeRe := regexp.MustCompile(`\b\d{1,2}:\d{2}\b`)
	// The marker counts only right after a showtime: every card also contains
	// a hidden legend ("✱ Proiezione in lingua originale").
	originalRe := regexp.MustCompile(`\d{1,2}:\d{2}[ \t\x{a0}]*✱`)
	spaces := regexp.MustCompile(`\s+`)

	var results []Film
	for idx := 1; idx < len(blocks); idx++ { // block 0 is before any heading: discarded
		block := blocks[idx]
		// The film's category (e.g. "Cinema sotto le stelle") appears in the
		// HTML right before the title, so it ends up at the tail of the
		// previous block. Matched against the site's own Italian wording.
		outdoorScreening := strings.Contains(strings.ToLower(lastNChars(blocks[idx-1], 200)), "cinema sotto le stelle")

		lines := strings.Split(block, "\n")
		var title string
		for _, l := range lines {
			l = strings.TrimSpace(l)
			if l != "" {
				title = l
				break
			}
		}
		if title == "" {
			continue
		}

		matches := dateRe.FindAllStringIndex(block, -1)
		if len(matches) == 0 {
			continue // block without dates: not a film card (e.g. menu, footer)
		}

		var showtimes []string
		originalVersion := false
		found := false

		for i, m := range matches {
			dateStr := strings.ToLower(spaces.ReplaceAllString(strings.TrimSpace(block[m[0]:m[1]]), " "))
			if dateStr != strings.ToLower(targetDate) {
				continue
			}
			found = true

			end := len(block)
			if i+1 < len(matches) {
				end = matches[i+1][0]
			}
			segment := block[m[1]:end]
			if i := strings.Index(segment, "Guarda il TRAILER"); i != -1 {
				segment = segment[:i]
			}
			showtimes = append(showtimes, timeRe.FindAllString(segment, -1)...)
			if originalRe.MatchString(segment) {
				originalVersion = true
			}
		}

		if found {
			results = append(results, Film{
				Title:            title,
				Showtimes:        showtimes,
				OriginalVersion:  originalVersion || originalTextRe.MatchString(title),
				OutdoorScreening: outdoorScreening,
			})
		}
	}
	return results
}

// lastNChars returns the last n runes of s (or the whole string if
// shorter), useful for inspecting only the tail of a text block.
func lastNChars(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}

// sortFilms sorts films by ascending start time.
func sortFilms(films []Film) {
	sort.SliceStable(films, func(i, j int) bool {
		oi, oj := "", ""
		if len(films[i].Showtimes) > 0 {
			oi = films[i].Showtimes[0]
		}
		if len(films[j].Showtimes) > 0 {
			oj = films[j].Showtimes[0]
		}
		return oi < oj
	})
}

// printDay prints the list of films for a single day.
func printDay(dateStr string, films []Film) {
	fmt.Printf("📅 %s\n", strings.Title(dateStr))
	if len(films) == 0 {
		fmt.Println("  Nessuna proiezione trovata per questo giorno.")
		fmt.Println()
		return
	}
	sortFilms(films)
	for _, f := range films {
		vo := ""
		if f.OriginalVersion {
			vo = "  [V.O.]"
		}
		outdoor := ""
		if f.OutdoorScreening {
			outdoor = "  [🌟 Sotto le stelle]"
		}
		showtimes := "orario da confermare (contatta il cinema)"
		if len(f.Showtimes) > 0 {
			showtimes = strings.Join(f.Showtimes, ", ")
		}
		fmt.Printf("  • %s%s%s — 🕒 %s\n", f.Title, vo, outdoor, showtimes)
	}
	fmt.Println()
}

// --- schema.org structured data (JSON-LD), not visible on the page but
// read by search engines and AI assistants to understand what the site
// shows. ---

type jsonLDAddress struct {
	Type            string `json:"@type"`
	AddressLocality string `json:"addressLocality"`
	AddressCountry  string `json:"addressCountry"`
}

type jsonLDMovieTheater struct {
	Type    string        `json:"@type"`
	Name    string        `json:"name"`
	Address jsonLDAddress `json:"address"`
}

type jsonLDMovie struct {
	Type string `json:"@type"`
	Name string `json:"name"`
}

type jsonLDScreeningEvent struct {
	Type          string             `json:"@type"`
	StartDate     string             `json:"startDate"`
	WorkPresented jsonLDMovie        `json:"workPresented"`
	Location      jsonLDMovieTheater `json:"location"`
	URL           string             `json:"url"`
	Description   string             `json:"description,omitempty"`
}

type jsonLDWebPage struct {
	Type        string `json:"@type"`
	Name        string `json:"name"`
	Description string `json:"description"`
	URL         string `json:"url"`
	InLanguage  string `json:"inLanguage"`
}

type jsonLDGraph struct {
	Context string        `json:"@context"`
	Graph   []interface{} `json:"@graph"`
}

// buildJSONLD generates the schema.org markup (WebPage + one ScreeningEvent
// per screening with a known time), to be embedded in a <script
// type="application/ld+json"> tag in the HTML page.
func buildJSONLD(all AllSchedules, pageTitle, description string) (template.JS, error) {
	loc, err := time.LoadLocation("Europe/Rome")
	if err != nil {
		loc = time.UTC
	}

	graph := []interface{}{
		jsonLDWebPage{
			Type:        "WebPage",
			Name:        pageTitle,
			Description: description,
			URL:         publicSiteURL,
			InLanguage:  "it",
		},
	}

	for _, cinema := range all.Cinemas {
		theater := jsonLDMovieTheater{
			Type: "MovieTheater",
			Name: cinema.Name,
			Address: jsonLDAddress{
				Type:            "PostalAddress",
				AddressLocality: "Vicenza",
				AddressCountry:  "IT",
			},
		}
		for _, day := range cinema.Days {
			date, err := time.ParseInLocation("2006-01-02", day.DateISO, loc)
			if err != nil {
				continue
			}
			for _, f := range day.Films {
				for _, showtime := range f.Showtimes {
					var hour, minute int
					if _, err := fmt.Sscanf(showtime, "%d:%d", &hour, &minute); err != nil {
						continue
					}
					start := time.Date(date.Year(), date.Month(), date.Day(), hour, minute, 0, 0, loc)
					var notes []string
					if f.OriginalVersion {
						notes = append(notes, "Proiezione in versione originale.")
					}
					if f.OutdoorScreening {
						notes = append(notes, "Rassegna Cinema sotto le stelle.")
					}
					eventDescription := strings.Join(notes, " ")
					graph = append(graph, jsonLDScreeningEvent{
						Type:      "ScreeningEvent",
						StartDate: start.Format(time.RFC3339),
						WorkPresented: jsonLDMovie{
							Type: "Movie",
							Name: f.Title,
						},
						Location:    theater,
						URL:         publicSiteURL,
						Description: eventDescription,
					})
				}
			}
		}
	}

	data := jsonLDGraph{Context: "https://schema.org", Graph: graph}
	b, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	return template.JS(b), nil
}

// pageData is what the HTML template receives: the schedules regrouped by
// day, plus the fields used only for SEO/AEO.
type pageData struct {
	UpdatedAt   string
	Cinemas     []CinemaSchedule
	Days        []pageDay
	PageTitle   string
	Description string
	PageURL     string
	JSONLD      template.JS
}

type pageDay struct {
	Date    string
	Cinemas []pageCinema
	Empty   []string // names of the cinemas without screenings that day
}

type pageCinema struct {
	Name, URL string
	Films     []Film
}

// pageDays regroups the schedules by day. A stale cinema may lack some days:
// those are left out instead of being shown as days without screenings.
func pageDays(all AllSchedules, from time.Time, numDays int) []pageDay {
	var out []pageDay
	for i := 0; i < numDays; i++ {
		date := from.AddDate(0, 0, i)
		day := pageDay{Date: italianDateString(date)}
		for _, c := range all.Cinemas {
			for _, d := range c.Days {
				if d.DateISO != date.Format(isoDate) {
					continue
				}
				if len(d.Films) == 0 {
					day.Empty = append(day.Empty, c.Name)
				} else {
					day.Cinemas = append(day.Cinemas, pageCinema{c.Name, c.URL, d.Films})
				}
			}
		}
		out = append(out, day)
	}
	return out
}

const pageHTMLTemplate = `<!DOCTYPE html>
<html lang="it">
<head>
<meta charset="UTF-8">
<title>{{.PageTitle}}</title>
<meta name="description" content="{{.Description}}">
<meta name="robots" content="index, follow">
<link rel="canonical" href="{{.PageURL}}">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta property="og:type" content="website">
<meta property="og:site_name" content="Cinema Vicenza">
<meta property="og:title" content="{{.PageTitle}}">
<meta property="og:description" content="{{.Description}}">
<meta property="og:url" content="{{.PageURL}}">
<meta property="og:locale" content="it_IT">
<meta name="twitter:card" content="summary">
<meta name="twitter:title" content="{{.PageTitle}}">
<meta name="twitter:description" content="{{.Description}}">
<script type="application/ld+json">{{.JSONLD}}</script>
<style>
  body { font-family: -apple-system, Helvetica, Arial, sans-serif; max-width: 720px; margin: 2rem auto; padding: 0 1rem; color: #1a1a1a; }
  h1 { font-size: 1.4rem; }
  .aggiornato { color: #777; font-size: 0.85rem; margin-bottom: 2rem; }
  .giorno { margin-bottom: 1.8rem; }
  .giorno h2 { font-size: 1.1rem; border-bottom: 2px solid #eee; padding-bottom: 0.3rem; text-transform: capitalize; }
  .film { padding: 0.4rem 0; border-bottom: 1px solid #f2f2f2; }
  .titolo { font-weight: 600; }
  .vo { color: #b34700; font-size: 0.8rem; }
  .stelle { color: #1a5276; font-size: 0.8rem; }
  .orari { color: #333; }
  .cinema { margin: 0.9rem 0 1.2rem; }
  .cinema h3 { font-size: 0.95rem; margin: 0 0 0.2rem; }
  .cinema h3 a { color: #7a1f2b; text-decoration: none; }
  .cinema h3 a:hover { text-decoration: underline; }
  .avviso { background: #fff4e0; padding: 0.5rem 0.8rem; font-size: 0.85rem; }
  .vuoto { color: #999; font-style: italic; }
</style>
</head>
<body>
  <h1>🎬 Programmazione cinema di Vicenza</h1>
  <div class="aggiornato">Aggiornato il: {{.UpdatedAt}}<br>
    Fonti: {{range $i, $c := .Cinemas}}{{if $i}}, {{end}}<a href="{{$c.URL}}">{{$c.Name}}</a>{{end}}</div>
  {{range .Cinemas}}{{if .Stale}}
  <p class="avviso">⚠️ {{.Name}}: ultimo aggiornamento non riuscito{{if .UpdatedAt}}, orari del {{.UpdatedAt}}{{else}}, orari non disponibili{{end}}.</p>
  {{end}}{{end}}
  {{range .Days}}
  <div class="giorno">
    <h2>📅 {{.Date}}</h2>
    {{range .Cinemas}}
    <div class="cinema">
      <h3><a href="{{.URL}}">{{.Name}}</a></h3>
      {{range .Films}}
      <div class="film">
        <span class="titolo">{{.Title}}</span>
        {{if .OriginalVersion}}<span class="vo">[V.O.]</span>{{end}}
        {{if .OutdoorScreening}}<span class="stelle">🌟 Sotto le stelle</span>{{end}}
        <div class="orari">🕒 {{if .Showtimes}}{{range $i, $o := .Showtimes}}{{if $i}}, {{end}}{{$o}}{{end}}{{else}}orario da confermare{{end}}</div>
      </div>
      {{end}}
    </div>
    {{end}}
    {{if .Empty}}<div class="vuoto">Nessuna proiezione: {{range $i, $n := .Empty}}{{if $i}}, {{end}}{{$n}}{{end}}.</div>{{end}}
  </div>
  {{end}}
</body>
</html>
`

func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil && filepath.Dir(path) != "." {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0644)
}

func writeHTML(path string, data pageData) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil && filepath.Dir(path) != "." {
		return err
	}
	tmpl, err := template.New("page").Parse(pageHTMLTemplate)
	if err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return tmpl.Execute(f, data)
}

// writeRobotsAndSitemap writes robots.txt and sitemap.xml in the same
// directory as the HTML page, to help search engines index the site.
func writeRobotsAndSitemap(dir string) error {
	robots := fmt.Sprintf("User-agent: *\nAllow: /\n\nSitemap: %ssitemap.xml\n", publicSiteURL)
	if err := os.WriteFile(filepath.Join(dir, "robots.txt"), []byte(robots), 0644); err != nil {
		return err
	}

	sitemap := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <url>
    <loc>%s</loc>
    <lastmod>%s</lastmod>
    <changefreq>weekly</changefreq>
    <priority>1.0</priority>
  </url>
</urlset>
`, publicSiteURL, time.Now().Format("2006-01-02"))
	return os.WriteFile(filepath.Join(dir, "sitemap.xml"), []byte(sitemap), 0644)
}

// loadPrevious reads the schedules published by an earlier run. A missing or
// unreadable file just means there is nothing to fall back to.
func loadPrevious(path string) map[string]CinemaSchedule {
	previous := map[string]CinemaSchedule{}
	data, err := os.ReadFile(path)
	if err != nil {
		return previous
	}
	var all AllSchedules
	if err := json.Unmarshal(data, &all); err != nil {
		return previous
	}
	for _, c := range all.Cinemas {
		previous[c.ID] = c
	}
	return previous
}

// staleSchedule returns the previous schedule limited to the days that are
// still relevant.
func staleSchedule(src Source, previous CinemaSchedule, from time.Time) CinemaSchedule {
	c := CinemaSchedule{ID: src.ID, Name: src.Name, URL: src.PageURL,
		UpdatedAt: previous.UpdatedAt, Stale: true, Days: []DaySchedule{}}
	for _, d := range previous.Days {
		if d.DateISO >= from.Format(isoDate) {
			c.Days = append(c.Days, d)
		}
	}
	return c
}

// collect fetches all the sources concurrently. The returned errors are
// keyed by source ID.
func collect(list []Source, previous map[string]CinemaSchedule, from time.Time, numDays int, now string) ([]CinemaSchedule, map[string]error) {
	cinemas := make([]CinemaSchedule, len(list))
	errs := make([]error, len(list))
	var wg sync.WaitGroup
	for i, src := range list {
		wg.Add(1)
		go func(i int, src Source) {
			defer wg.Done()
			raw, err := fetchHTML(src.FetchURL)
			var screenings []Screening
			if err == nil {
				screenings, err = src.Parse(raw, from, numDays)
			}
			if err != nil {
				errs[i] = err
				cinemas[i] = staleSchedule(src, previous[src.ID], from)
				return
			}
			cinemas[i] = CinemaSchedule{ID: src.ID, Name: src.Name, URL: src.PageURL,
				UpdatedAt: now, Days: groupByDay(screenings, from, numDays)}
		}(i, src)
	}
	wg.Wait()

	failed := map[string]error{}
	for i, err := range errs {
		if err != nil {
			failed[list[i].ID] = err
		}
	}
	return cinemas, failed
}

func fatal(message string, err error) {
	fmt.Println(message, err)
	os.Exit(1)
}

func main() {
	weekFlag := flag.Bool("week", false, "show/export the next 7 days instead of just one")
	dateFlag := flag.String("date", "", "specific date in dd-mm-yyyy format (default: today)")
	outFlag := flag.String("out", "", "output JSON file path for the Odeon only (e.g. docs/programmazione.json)")
	allFlag := flag.String("all", "", "output JSON file path for all the cinemas (e.g. docs/cinema-vicenza.json)")
	htmlOutFlag := flag.String("html", "", "output HTML file path (e.g. docs/index.html)")
	flag.Parse()

	rome, err := time.LoadLocation("Europe/Rome")
	if err != nil {
		rome = time.UTC
	}
	target := time.Now().In(rome)
	now := target.Format("02-01-2006 15:04 MST")
	if *dateFlag != "" {
		t, err := time.Parse("02-01-2006", *dateFlag)
		if err != nil {
			fmt.Println("Formato data non valido. Usa GG-MM-AAAA, es: 25-07-2026")
			os.Exit(1)
		}
		target = t
	}
	numDays := 1
	if *weekFlag {
		numDays = 7
	}

	previous := map[string]CinemaSchedule{}
	if *allFlag != "" {
		previous = loadPrevious(*allFlag)
	}
	cinemas, failed := collect(sources, previous, target, numDays, now)
	all := AllSchedules{UpdatedAt: now, Cinemas: cinemas}

	// Always print to screen, regardless of the generated files.
	for _, c := range cinemas {
		fmt.Printf("🎬 %s\n\n", c.Name)
		for _, d := range c.Days {
			printDay(d.Date, d.Films)
		}
	}

	if *outFlag != "" {
		if _, bad := failed["odeon"]; bad {
			fmt.Println("⚠️ JSON Odeon non aggiornato:", *outFlag)
		} else {
			for _, c := range cinemas {
				if c.ID != "odeon" {
					continue
				}
				if err := writeJSON(*outFlag, Schedule{Cinema: c.Name, UpdatedAt: c.UpdatedAt, Days: c.Days}); err != nil {
					fatal("Errore nella scrittura del file JSON:", err)
				}
				fmt.Println("✅ JSON scritto in:", *outFlag)
			}
		}
	}
	if *allFlag != "" {
		if err := writeJSON(*allFlag, all); err != nil {
			fatal("Errore nella scrittura del file JSON:", err)
		}
		fmt.Println("✅ JSON scritto in:", *allFlag)
	}
	if *htmlOutFlag != "" {
		period := "per " + italianDateString(target)
		titlePeriod := italianDateShort(target)
		if *weekFlag {
			last := italianDateShort(target.AddDate(0, 0, numDays-1))
			period = fmt.Sprintf("dal %s al %s", italianDateShort(target), last)
			titlePeriod += " / " + last
		}
		pageTitle := "Programmazione cinema di Vicenza – " + titlePeriod
		description := fmt.Sprintf(
			"Film e orari dei cinema Odeon, Spazio Roma, Patronato Leone XIII e Araceli di Vicenza %s. Aggiornato il %s.",
			period, now)

		jsonLD, err := buildJSONLD(all, pageTitle, description)
		if err != nil {
			fatal("Errore nella generazione dei dati strutturati:", err)
		}
		data := pageData{
			UpdatedAt:   now,
			Cinemas:     cinemas,
			Days:        pageDays(all, target, numDays),
			PageTitle:   pageTitle,
			Description: description,
			PageURL:     publicSiteURL,
			JSONLD:      jsonLD,
		}
		if err := writeHTML(*htmlOutFlag, data); err != nil {
			fatal("Errore nella scrittura del file HTML:", err)
		}
		fmt.Println("✅ HTML scritto in:", *htmlOutFlag)

		if err := writeRobotsAndSitemap(filepath.Dir(*htmlOutFlag)); err != nil {
			fatal("Errore nella scrittura di robots.txt/sitemap.xml:", err)
		}
		fmt.Println("✅ robots.txt e sitemap.xml scritti in:", filepath.Dir(*htmlOutFlag))
	}

	for _, src := range sources {
		if err, bad := failed[src.ID]; bad {
			fmt.Printf("❌ %s: %v\n", src.Name, err)
		}
	}
	if len(failed) > 0 {
		os.Exit(1)
	}
}
