package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const (
	transitousAPI   = "https://api.transitous.org/api"
	transitousAgent = "line-rail-bot/1.0 (+https://github.com/h-tsuboi918/line-rail-bot)"
)

// transitousClient は Transitous API への問い合わせを担当する。
type transitousClient struct {
	httpClient *http.Client
}

type stationResult struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	Type  string   `json:"type"`
	Lat   float64  `json:"lat"`
	Lon   float64  `json:"lon"`
	Modes []string `json:"modes"`
}

type transitItinerary struct {
	Legs []transitLeg `json:"legs"`
}

type transitLeg struct {
	Mode      string    `json:"mode"`
	StartTime time.Time `json:"startTime"`
	EndTime   time.Time `json:"endTime"`
	From      struct {
		Name string `json:"name"`
	} `json:"from"`
	To                transitStop   `json:"to"`
	IntermediateStops []transitStop `json:"intermediateStops"`
}

type transitStop struct {
	Name      string    `json:"name"`
	Arrival   time.Time `json:"arrival"`
	Cancelled bool      `json:"cancelled"`
}

func newTransitousClient(httpClient *http.Client) *transitousClient {
	return &transitousClient{httpClient: httpClient}
}

// findStations は同名かつ鉄道モードを持つ駅候補の STOP ID を最大 maxStationCand 件まで返す。
func (c *transitousClient) findStations(ctx context.Context, name string) ([]string, error) {
	var results []stationResult
	params := url.Values{"text": {name}, "language": {"ja"}, "type": {"STOP"}}
	if err := c.get(ctx, "/v1/geocode", params, &results); err != nil {
		return nil, err
	}

	target := stationKey(name)
	seen := make(map[string]struct{}, maxStationCand)
	stations := make([]string, 0, maxStationCand)
	for _, result := range results {
		if result.Type != "STOP" || result.ID == "" || stationKey(result.Name) != target || !hasRailMode(result.Modes) {
			continue
		}
		if _, exists := seen[result.ID]; exists {
			continue
		}
		seen[result.ID] = struct{}{}
		stations = append(stations, result.ID)
		if len(stations) >= maxStationCand {
			break
		}
	}
	if len(stations) == 0 {
		return nil, errUnknownStation
	}
	return stations, nil
}

// planRoute は指定した出発・到着座標と出発時刻から鉄道経路を検索する。
func (c *transitousClient) planRoute(ctx context.Context, origin, destination string, departureTime time.Time) ([]transitItinerary, error) {
	params := url.Values{
		"fromPlace":      {origin},
		"toPlace":        {destination},
		"time":           {departureTime.Format(time.RFC3339)},
		"transitModes":   {"RAIL,SUBWAY,SUBURBAN"},
		"numItineraries": {"1"},
	}
	var result struct {
		Itineraries []transitItinerary `json:"itineraries"`
	}
	if err := c.get(ctx, "/v5/plan", params, &result); err != nil {
		return nil, err
	}
	return result.Itineraries, nil
}

func (c *transitousClient) get(ctx context.Context, path string, query url.Values, result any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, transitousAPI+path+"?"+query.Encode(), nil)
	if err != nil {
		return fmt.Errorf("build Transitous %s request", path)
	}
	req.Header.Set("User-Agent", transitousAgent)
	response, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("Transitous %s request failed (%T)", path, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("Transitous %s returned HTTP %d", path, response.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 4*maxHTTPBodySize)).Decode(result); err != nil {
		return fmt.Errorf("decode Transitous %s response (%T)", path, err)
	}
	return nil
}

func hasRailMode(modes []string) bool {
	for _, mode := range modes {
		if isRailMode(mode) {
			return true
		}
	}
	return false
}

func isRailMode(mode string) bool {
	switch mode {
	case "RAIL", "REGIONAL_RAIL", "HIGH_SPEED_RAIL", "LONG_DISTANCE", "NIGHT_RAIL", "SUBWAY", "SUBURBAN", "METRO", "TRAM", "MONORAIL":
		return true
	default:
		return false
	}
}
