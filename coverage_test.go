package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBearerToken(t *testing.T) {
	tests := []struct {
		name    string
		header  string
		wantTok string
		wantOK  bool
	}{
		{name: "valid", header: "Bearer abc123", wantTok: "abc123", wantOK: true},
		{name: "lowercase scheme", header: "bearer abc123", wantTok: "abc123", wantOK: true},
		{name: "uppercase scheme", header: "BEARER abc123", wantTok: "abc123", wantOK: true},
		{name: "mixed-case scheme", header: "BeArEr abc123", wantTok: "abc123", wantOK: true},
		{name: "token with punctuation", header: "Bearer a.b_c-d~1", wantTok: "a.b_c-d~1", wantOK: true},
		{name: "empty header", header: "", wantOK: false},
		{name: "scheme only", header: "Bearer", wantOK: false},
		{name: "scheme and space, no token", header: "Bearer ", wantOK: false},
		{name: "token contains space", header: "Bearer abc def", wantOK: false},
		{name: "leading space before scheme", header: " Bearer abc", wantOK: false},
		{name: "tab instead of space", header: "Bearer\tabc", wantOK: false},
		{name: "wrong scheme", header: "Basic abc123", wantOK: false},
		{name: "scheme without space", header: "Bearerabc123", wantOK: false},
		{name: "shorter than prefix", header: "Bear", wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := bearerToken(tt.header)
			if ok != tt.wantOK {
				t.Fatalf("bearerToken(%q) ok = %v, want %v", tt.header, ok, tt.wantOK)
			}
			if ok && got != tt.wantTok {
				t.Fatalf("bearerToken(%q) token = %q, want %q", tt.header, got, tt.wantTok)
			}
		})
	}
}

func TestTokenMatches(t *testing.T) {
	tests := []struct {
		name      string
		got       string
		want      string
		wantMatch bool
	}{
		{name: "identical", got: "secret", want: "secret", wantMatch: true},
		{name: "different", got: "secret", want: "other", wantMatch: false},
		{name: "prefix of want", got: "sec", want: "secret", wantMatch: false},
		{name: "case differs", got: "Secret", want: "secret", wantMatch: false},
		{name: "both empty", got: "", want: "", wantMatch: true},
		{name: "empty vs non-empty", got: "", want: "secret", wantMatch: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tokenMatches(tt.got, tt.want); got != tt.wantMatch {
				t.Fatalf("tokenMatches(%q, %q) = %v, want %v", tt.got, tt.want, got, tt.wantMatch)
			}
		})
	}
}

func TestTanksHandler(t *testing.T) {
	fresh := time.Now().UTC()
	stale := fresh.Add(-scrapeFreshness - time.Minute)
	reading := []Tank{{TankName: "House", Gallons: 1200, Percent: 40}}

	tests := []struct {
		name       string
		data       []Tank
		err        string
		updated    time.Time
		wantStatus int
		wantStale  bool
		wantErr    string
	}{
		{
			name:       "no data yet",
			wantStatus: http.StatusServiceUnavailable,
			wantErr:    "data not yet available, please retry shortly",
		},
		{
			name:       "fresh reading",
			data:       reading,
			updated:    fresh,
			wantStatus: http.StatusOK,
			wantStale:  false,
		},
		{
			name:       "reading just inside the grace period is not stale",
			data:       reading,
			updated:    fresh.Add(-pollInterval - 5*time.Minute),
			wantStatus: http.StatusOK,
			wantStale:  false,
		},
		{
			name:       "reading with scrape error is stale",
			data:       reading,
			err:        "login failed",
			updated:    fresh,
			wantStatus: http.StatusOK,
			wantStale:  true,
		},
		{
			name:       "reading older than freshness window is stale",
			data:       reading,
			updated:    stale,
			wantStatus: http.StatusOK,
			wantStale:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("API_TOKEN", testToken)
			resetCache(tt.data, tt.err, tt.updated)

			rr := httptest.NewRecorder()
			tanksHandler(rr, authedRequest(http.MethodGet, "/tanks"))

			if rr.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rr.Code, tt.wantStatus)
			}
			body := decodeJSON(t, rr)
			if tt.wantErr != "" {
				if body["error"] != tt.wantErr {
					t.Fatalf("error = %#v, want %s", body["error"], tt.wantErr)
				}
				return
			}
			if body["stale"] != tt.wantStale {
				t.Fatalf("stale = %#v, want %v", body["stale"], tt.wantStale)
			}
			tanks, ok := body["tanks"].([]any)
			if !ok || len(tanks) != len(tt.data) {
				t.Fatalf("tanks = %#v, want %d readings", body["tanks"], len(tt.data))
			}
			for i, want := range tt.data {
				got, ok := tanks[i].(map[string]any)
				if !ok {
					t.Fatalf("tank %d = %#v, want an object", i, tanks[i])
				}
				if got["tank_name"] != want.TankName {
					t.Fatalf("tank %d tank_name = %#v, want %s", i, got["tank_name"], want.TankName)
				}
				if got["gallons"] != float64(want.Gallons) {
					t.Fatalf("tank %d gallons = %#v, want %d", i, got["gallons"], want.Gallons)
				}
				if got["percent"] != float64(want.Percent) {
					t.Fatalf("tank %d percent = %#v, want %d", i, got["percent"], want.Percent)
				}
			}
			updated, ok := body["updated_at"].(string)
			if !ok {
				t.Fatalf("updated_at = %#v, want an RFC 3339 timestamp", body["updated_at"])
			}
			gotUpdated, err := time.Parse(time.RFC3339, updated)
			if err != nil {
				t.Fatalf("updated_at %q does not parse: %v", updated, err)
			}
			if !gotUpdated.Equal(tt.updated) {
				t.Fatalf("updated_at = %s, want %s", gotUpdated, tt.updated)
			}
		})
	}
}

func TestFetch(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		redirect   string
		wantErrSub string
		wantErr    bool
	}{
		{name: "ok", status: http.StatusOK, body: "<h1>tanks</h1>"},
		{
			name:       "server error",
			status:     http.StatusInternalServerError,
			body:       "boom",
			wantErr:    true,
			wantErrSub: "status 500",
		},
		{
			name:       "not found",
			status:     http.StatusNotFound,
			body:       "nope",
			wantErr:    true,
			wantErrSub: "status 404",
		},
		{
			name:       "302 without Location",
			status:     http.StatusFound,
			body:       "",
			wantErr:    true,
			wantErrSub: "status 302",
		},
		{
			name:     "redirect is followed to success",
			status:   http.StatusOK,
			body:     "<h1>tanks</h1>",
			redirect: "/final",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if ua := r.Header.Get("User-Agent"); ua != userAgent {
					t.Errorf("User-Agent = %q, want %q", ua, userAgent)
				}
				if tt.redirect != "" && r.URL.Path != tt.redirect {
					http.Redirect(w, r, tt.redirect, http.StatusFound)
					return
				}
				w.WriteHeader(tt.status)
				w.Write([]byte(tt.body))
			}))
			t.Cleanup(srv.Close)

			client, err := newClient()
			if err != nil {
				t.Fatal(err)
			}
			req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
			doc, err := fetch(client, req)

			if tt.wantErr {
				if err == nil {
					t.Fatalf("fetch returned doc with no error, want error containing %q", tt.wantErrSub)
				}
				if !strings.Contains(err.Error(), tt.wantErrSub) {
					t.Fatalf("error = %q, want it to contain %q", err, tt.wantErrSub)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if doc.Find("h1").Length() != 1 {
				t.Fatal("parsed document missing expected content")
			}
		})
	}
}

func TestTankFromExtractRounding(t *testing.T) {
	tests := []struct {
		name    string
		percent string
		want    int
	}{
		{name: "rounds down below half", percent: "41.4", want: 41},
		{name: "rounds half away from zero", percent: "42.5", want: 43},
		{name: "rounds up above half", percent: "41.6", want: 42},
		{name: "zero", percent: "0", want: 0},
		{name: "hundred", percent: "100", want: 100},
		{name: "integer float", percent: "42.0", want: 42},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tank, err := tankFromExtract("House", tt.percent, "Approximately 10 gallons")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tank.Percent != tt.want {
				t.Fatalf("Percent = %d, want %d", tank.Percent, tt.want)
			}
		})
	}
}
