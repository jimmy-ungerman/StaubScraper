package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/PuerkitoBio/goquery"
)

const (
	userAgent = "staubscrape (+https://github.com/jimmy-ungerman/staubScrape)"

	// maxBodyBytes bounds how much of a portal response is parsed.
	maxBodyBytes = 5 << 20

	pollInterval    = 2 * time.Hour
	scrapeFreshness = pollInterval + 15*time.Minute
)

var (
	baseURL   = "https://edstaub.myfuelportal.com"
	email     = os.Getenv("EMAIL")
	password  = os.Getenv("PASSWORD")
	gallonsRe = regexp.MustCompile(`Approximately\s+([\d,]+)\s+gallons`)
)

type Tank struct {
	TankName string `json:"tank_name"`
	Gallons  int    `json:"gallons"`
	Percent  int    `json:"percent"`
}

var cache struct {
	sync.RWMutex
	data      []Tank
	err       string
	updatedAt time.Time
}

var errLoginRequired = errors.New("not logged in; check EMAIL and PASSWORD")

// listenPort is the port the server binds and the health subcommand probes.
func listenPort() string {
	if p := os.Getenv("PORT"); p != "" {
		return p
	}
	return "5123"
}

func newClient() (*http.Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	return &http.Client{Jar: jar, Timeout: 30 * time.Second}, nil
}

// fetch requests a page and parses it. Callers check isLoginPage on the result:
// a page that still shows the login form means the session was never
// established or has expired.
func fetch(client *http.Client, req *http.Request) (*goquery.Document, error) {
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s %s: status %d", req.Method, req.URL.Path, resp.StatusCode)
	}
	limited := &io.LimitedReader{R: resp.Body, N: maxBodyBytes}
	doc, err := goquery.NewDocumentFromReader(limited)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", req.URL.Path, err)
	}
	// A body that fills the limit may have more behind it; a truncated page
	// must not be mistaken for the real one.
	if limited.N == 0 {
		var extra [1]byte
		switch _, err := io.ReadFull(resp.Body, extra[:]); err {
		case nil:
			return nil, fmt.Errorf("%s %s: response exceeds %d bytes", req.Method, req.URL.Path, maxBodyBytes)
		case io.EOF:
		default:
			return nil, fmt.Errorf("read %s: %w", req.URL.Path, err)
		}
	}
	return doc, nil
}

func isLoginPage(doc *goquery.Document) bool {
	return doc.Find(`form[action="/Account/Login"]`).Length() > 0
}

func login(client *http.Client) error {
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/Account/Login", nil)
	doc, err := fetch(client, req)
	if err != nil {
		return err
	}
	token, ok := doc.Find(`form[action="/Account/Login"] input[name="__RequestVerificationToken"]`).Attr("value")
	if !ok {
		return fmt.Errorf("login form has no verification token")
	}

	form := url.Values{
		"__RequestVerificationToken": {token},
		"EmailAddress":               {email},
		"Password":                   {password},
		"RememberMe":                 {"false"},
	}
	req, _ = http.NewRequest(http.MethodPost, baseURL+"/Account/Login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	doc, err = fetch(client, req)
	if err != nil {
		return err
	}
	if isLoginPage(doc) {
		return errLoginRequired
	}
	return nil
}

func scrape() ([]Tank, error) {
	client, err := newClient()
	if err != nil {
		return nil, err
	}
	log.Print("step: login")
	if err := login(client); err != nil {
		return nil, fmt.Errorf("login: %w", err)
	}
	log.Print("step: fetch tanks")
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/Tank", nil)
	doc, err := fetch(client, req)
	if err != nil {
		return nil, err
	}
	if isLoginPage(doc) {
		return nil, errLoginRequired
	}
	return parseTanks(doc)
}

// parseTanks reads every tank row that reports a level. Rows without a gauge
// (e.g. counter-sale accounts) are skipped.
func parseTanks(doc *goquery.Document) ([]Tank, error) {
	var tanks []Tank
	var rowErr error
	doc.Find("div.tank-row").EachWithBreak(func(_ int, row *goquery.Selection) bool {
		bar := row.Find("div.progress-bar")
		if bar.Length() == 0 {
			return true
		}
		percentText, _ := bar.Attr("aria-valuenow")
		tank, err := tankFromExtract(
			row.Find("span.text-larger").First().Text(),
			percentText,
			bar.Parent().Parent().Text(),
		)
		if err != nil {
			rowErr = err
			return false
		}
		tanks = append(tanks, tank)
		return true
	})
	if rowErr != nil {
		return nil, rowErr
	}
	if len(tanks) == 0 {
		return nil, fmt.Errorf("no tank readings found")
	}
	return tanks, nil
}

func tankFromExtract(tankName, percentText, gallonsText string) (Tank, error) {
	name := strings.TrimSpace(tankName)
	if name == "" {
		return Tank{}, fmt.Errorf("tank name missing")
	}
	m := gallonsRe.FindStringSubmatch(gallonsText)
	if len(m) < 2 {
		return Tank{}, fmt.Errorf("gallons text missing")
	}
	gallons, err := strconv.Atoi(strings.ReplaceAll(m[1], ",", ""))
	if err != nil {
		return Tank{}, fmt.Errorf("parse gallons: %w", err)
	}
	pct, err := strconv.ParseFloat(percentText, 64)
	if err != nil {
		return Tank{}, fmt.Errorf("parse percent %q: %w", percentText, err)
	}
	return Tank{
		TankName: name,
		Gallons:  gallons,
		Percent:  int(math.Round(pct)),
	}, nil
}

// retryDelays are the waits after consecutive failed scrapes, before falling
// back to pollInterval.
var retryDelays = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}

// nextDelay returns how long to wait given the number of consecutive failures.
func nextDelay(failures int) time.Duration {
	if failures > 0 && failures <= len(retryDelays) {
		return retryDelays[failures-1]
	}
	return pollInterval
}

// refresh runs one scrape and records the result in the cache. It reports
// whether the scrape succeeded.
func refresh(scrape func() ([]Tank, error)) bool {
	tanks, err := scrape()
	cache.Lock()
	defer cache.Unlock()
	if err != nil {
		cache.err = err.Error()
		log.Printf("scrape failed: %v", err)
		return false
	}
	cache.data = tanks
	cache.err = ""
	cache.updatedAt = time.Now().UTC()
	log.Printf("cache updated: %+v", tanks)
	return true
}

// poll scrapes until ctx is cancelled.
func poll(ctx context.Context, scrape func() ([]Tank, error)) {
	failures := 0
	for {
		if refresh(scrape) {
			failures = 0
		} else {
			failures++
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(nextDelay(failures)):
		}
	}
}

func tanksHandler(w http.ResponseWriter, r *http.Request) {
	if !authorize(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	cache.RLock()
	defer cache.RUnlock()

	// No successful scrape yet (startup)
	if cache.data == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		json.NewEncoder(w).Encode(map[string]string{"error": "data not yet available, please retry shortly"})
		return
	}
	// Scrape failed or the poller stalled but we have old data — serve it so HA never sees a gap
	json.NewEncoder(w).Encode(map[string]any{
		"tanks":      cache.data,
		"updated_at": cache.updatedAt,
		"stale":      cache.err != "" || time.Since(cache.updatedAt) > scrapeFreshness,
	})
}

func healthHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

func scrapeHealthHandler(w http.ResponseWriter, r *http.Request) {
	if !authorize(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	cache.RLock()
	defer cache.RUnlock()

	if errMsg := scrapeUnhealthyReason(); errMsg != "" {
		w.WriteHeader(http.StatusServiceUnavailable)
		json.NewEncoder(w).Encode(map[string]any{
			"status":     "fail",
			"error":      errMsg,
			"updated_at": cache.updatedAt,
		})
		return
	}
	json.NewEncoder(w).Encode(map[string]any{
		"status":     "ok",
		"updated_at": cache.updatedAt,
	})
}

// scrapeUnhealthyReason reports why the latest Staub reading is not usable.
// Caller must hold cache.RLock.
func scrapeUnhealthyReason() string {
	if cache.err != "" {
		return cache.err
	}
	if len(cache.data) == 0 || strings.TrimSpace(cache.data[0].TankName) == "" {
		return "no successful scrape"
	}
	if cache.updatedAt.IsZero() || time.Since(cache.updatedAt) > scrapeFreshness {
		return "scrape data is stale"
	}
	return ""
}

func authorize(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Content-Type", "application/json")
	configured := os.Getenv("API_TOKEN")
	if configured == "" {
		w.WriteHeader(http.StatusServiceUnavailable)
		json.NewEncoder(w).Encode(map[string]string{"error": "api token is not configured"})
		return false
	}
	got, ok := bearerToken(r.Header.Get("Authorization"))
	if !ok || !tokenMatches(got, configured) {
		log.Printf("unauthorized %s %s from %s", r.Method, r.URL.Path, r.RemoteAddr)
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
		return false
	}
	return true
}

func bearerToken(header string) (string, bool) {
	const prefix = "Bearer "
	if len(header) < len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return "", false
	}
	token := header[len(prefix):]
	if token == "" || strings.Contains(token, " ") {
		return "", false
	}
	return token, true
}

func tokenMatches(got, want string) bool {
	sumGot := sha256.Sum256([]byte(got))
	sumWant := sha256.Sum256([]byte(want))
	return subtle.ConstantTimeCompare(sumGot[:], sumWant[:]) == 1
}

func healthcheck(url string) error {
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var body struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK || body.Status != "ok" {
		return fmt.Errorf("status %d %q", resp.StatusCode, body.Status)
	}
	return nil
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "health" {
		if err := healthcheck("http://127.0.0.1:" + listenPort() + "/health"); err != nil {
			log.Printf("health check: %v", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if os.Getenv("API_TOKEN") == "" {
		log.Println("API_TOKEN is unset; tank routes will reject requests")
	}
	if email == "" || password == "" {
		log.Println("EMAIL or PASSWORD is unset; scrapes will fail to log in")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go poll(ctx, scrape)
	mux := http.NewServeMux()
	mux.HandleFunc("/tanks", tanksHandler)
	mux.HandleFunc("/health", healthHandler)
	mux.HandleFunc("/health/scrape", scrapeHealthHandler)
	srv := &http.Server{
		Addr:              ":" + listenPort(),
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("shutdown: %v", err)
		}
	}()
	log.Println("Listening on :" + listenPort())
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	<-shutdownDone
	log.Println("Shut down")
}
