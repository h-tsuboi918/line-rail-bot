package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

type routeTestTransport func(*http.Request) (*http.Response, error)

func (f routeTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestReplyForTextReturnsRailTimes(t *testing.T) {
	for _, test := range []struct {
		name             string
		subDestination   string
		intermediateLine string
	}{
		{name: "unset"},
		{name: "intermediate stop", subDestination: "途中", intermediateLine: "途中 17:50着\n"},
		{name: "transfer stop", subDestination: "乗換", intermediateLine: "乗換 18:00着\n"},
		{name: "cancelled stop", subDestination: "運休"},
		{name: "destination only", subDestination: "到着"},
		{name: "outside the route", subDestination: "別経路"},
	} {
		t.Run(test.name, func(t *testing.T) {
			testRailTimes(t, test.subDestination, test.intermediateLine)
		})
	}
}

func testRailTimes(t *testing.T, subDestination, intermediateLine string) {
	t.Helper()
	location := time.FixedZone("JST", 9*60*60)
	bot := homeBot{
		destination:    "35.0,139.0",
		subDestination: subDestination,
		location:       location,
		httpClient: &http.Client{Transport: routeTestTransport(func(req *http.Request) (*http.Response, error) {
			if req.Header.Get("User-Agent") != transitousAgent {
				t.Fatal("missing Transitous User-Agent")
			}
			var body string
			switch req.URL.Path {
			case "/api/v1/geocode":
				body = `[{"name":"出発","type":"STOP","modes":["BUS"]},{"name":"出発","type":"STOP","lat":35.1,"lon":139.1,"modes":["REGIONAL_RAIL"]}]`
			case "/api/v5/plan":
				query := req.URL.Query()
				if query.Get("toPlace") != "35.0,139.0" || query.Get("fromPlace") != "35.100000,139.100000" || query.Get("time") != "2026-12-05T17:29:00+09:00" {
					t.Fatal("incorrect route parameters")
				}
				body = `{"itineraries":[{"legs":[
					{"mode":"WALK","startTime":"2026-12-05T08:29:00Z"},
					{"mode":"REGIONAL_RAIL","startTime":"2026-12-05T08:34:00Z","endTime":"2026-12-05T09:00:00Z","from":{"name":"出発 Shuppatsu"},"to":{"name":"乗換 Norikae"},
						"intermediateStops":[{"name":"途中 Intermediate","arrival":"2026-12-05T08:50:00Z"},{"name":"運休 Unkyu","arrival":"2026-12-05T08:55:00Z","cancelled":true}]},
					{"mode":"REGIONAL_RAIL","startTime":"2026-12-05T09:04:00Z","endTime":"2026-12-05T09:18:00Z","from":{"name":"乗換 Norikae"},"to":{"name":"到着 Tōchaku"}},
					{"mode":"WALK","endTime":"2026-12-05T09:21:00Z"}
				]}]}`
			default:
				t.Fatalf("unexpected endpoint: %s", req.URL.Path)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})},
	}

	route, err := bot.replyForText(context.Background(), "出発 17:29", time.Date(2026, 12, 5, 12, 0, 0, 0, location))
	if err != nil {
		t.Fatal(err)
	}
	if want := "出発 17:34発\n" + intermediateLine + "到着 18:18着"; route.text != want {
		t.Fatalf("route.text = %q, want %q", route.text, want)
	}
	if route.fromStation != "出発" || route.toStation != "到着" {
		t.Fatalf("stations = (%q, %q), want (出発, 到着)", route.fromStation, route.toStation)
	}
	wantTime := time.Date(2026, 12, 5, 17, 34, 0, 0, location)
	if !route.departureTime.Equal(wantTime) {
		t.Fatalf("departureTime = %v, want %v", route.departureTime, wantTime)
	}
}

func TestReplyForTextPicksFastestStationCandidate(t *testing.T) {
	location := time.FixedZone("JST", 9*60*60)
	bot := homeBot{
		destination:    "35.584960,139.582030",
		subDestination: "センター北",
		location:       location,
		httpClient: &http.Client{Transport: routeTestTransport(func(req *http.Request) (*http.Response, error) {
			var body string
			switch req.URL.Path {
			case "/api/v1/geocode":
				body = `[
					{"name":"新横浜","type":"STOP","lat":35.506832,"lon":139.617580,"modes":["HIGHSPEED_RAIL","REGIONAL_RAIL"]},
					{"name":"新横浜","type":"STOP","lat":35.508430,"lon":139.617340,"modes":["REGIONAL_RAIL","SUBWAY"]}
				]`
			case "/api/v5/plan":
				if req.URL.Query().Get("fromPlace") == "35.506832,139.617580" {
					// JR経由（遅い・センター北を通らない）
					body = `{"itineraries":[{"legs":[
						{"mode":"REGIONAL_RAIL","startTime":"2026-12-05T12:03:00Z","endTime":"2026-12-05T12:46:00Z","from":{"name":"新横浜 Shin-Yokohama"},"to":{"name":"宮前平 Miyamaedaira"}}
					]}]}`
				} else {
					// 地下鉄経由（速い・センター北を通る）
					body = `{"itineraries":[{"legs":[
						{"mode":"SUBWAY","startTime":"2026-12-05T12:04:00Z","endTime":"2026-12-05T12:21:00Z","from":{"name":"新横浜 Shin-Yokohama"},"to":{"name":"あざみ野 Azamino"},
							"intermediateStops":[{"name":"センター北 Center Kita","arrival":"2026-12-05T12:15:00Z"}]},
						{"mode":"REGIONAL_RAIL","startTime":"2026-12-05T12:29:00Z","endTime":"2026-12-05T12:37:00Z","from":{"name":"あざみ野 Azamino"},"to":{"name":"宮前平 Miyamaedaira"}}
					]}]}`
				}
			default:
				t.Fatalf("unexpected endpoint: %s", req.URL.Path)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})},
	}

	route, err := bot.replyForText(context.Background(), "新横浜 21:00", time.Date(2026, 12, 5, 20, 0, 0, 0, location))
	if err != nil {
		t.Fatal(err)
	}
	want := "新横浜 21:04発\nセンター北 21:15着\n宮前平 21:37着"
	if route.text != want {
		t.Fatalf("route.text = %q, want %q", route.text, want)
	}
}

func TestNormalizeStationName(t *testing.T) {
	for _, tc := range []struct {
		in, want string
	}{
		{"新横浜 Shin-Yokohama", "新横浜"},
		{"センター北 Center Kita", "センター北"},
		{"十日市場 Tōkaichiba", "十日市場"},
		{"たまプラーザ Tama-plaza", "たまプラーザ"},
		{"YRP野比 YRP Nobi", "YRP野比"},
		{"横浜", "横浜"},
	} {
		if got := normalizeStationName(tc.in); got != tc.want {
			t.Errorf("normalizeStationName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestJorudanSearchURL(t *testing.T) {
	location := time.FixedZone("JST", 9*60*60)
	rawURL := jorudanSearchURL("東京 Tokyo", "立川 Tachikawa", time.Date(2026, 12, 5, 8, 5, 0, 0, location))
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Scheme != "https" || parsed.Host != "www.jorudan.co.jp" || parsed.Path != "/norikae/cgi/nori.cgi" {
		t.Fatalf("unexpected URL base: %s", rawURL)
	}
	q := parsed.Query()
	for k, want := range map[string]string{
		"Sok":  "1",
		"eki1": "東京",
		"eki2": "立川",
		"Dym":  "202612",
		"Ddd":  "05",
		"Dhh":  "08",
		"Dmn1": "0",
		"Dmn2": "5",
		"Cway": "0",
	} {
		if got := q.Get(k); got != want {
			t.Errorf("query[%s] = %q, want %q", k, got, want)
		}
	}
}

func TestRouteCard(t *testing.T) {
	location := time.FixedZone("JST", 9*60*60)
	route := routeResult{
		text:          "東京 08:00発\n新宿 08:15着\n立川 08:45着",
		fromStation:   "東京",
		toStation:     "立川",
		departureTime: time.Date(2026, 12, 5, 8, 0, 0, 0, location),
	}
	raw, err := json.Marshal(routeCard(route))
	if err != nil {
		t.Fatal(err)
	}
	cardJSON := string(raw)
	for _, want := range []string{
		`"type":"template"`, `"type":"carousel"`,
		"乗換案内検索結果", "東京 08:00発", "新宿 08:15着", "立川 08:45着",
		"詳細情報", "https://www.jorudan.co.jp/norikae/cgi/nori.cgi?",
	} {
		if !strings.Contains(cardJSON, want) {
			t.Errorf("card lacks %q: %s", want, cardJSON)
		}
	}
}
