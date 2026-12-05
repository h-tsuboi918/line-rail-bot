package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxStationLength = 100
	maxStationCand   = 3
)

var (
	departureTimePattern = regexp.MustCompile(`^(.+?)[[:space:]　]*([01][0-9]|2[0-3]):?([0-5][0-9])$`)
	invalidTimeSuffix    = regexp.MustCompile(`[[:space:]　]*[0-9]{1,2}:?[0-9]{2}$`)

	errHelpRequested     = errors.New("help requested")
	errInvalidRouteInput = errors.New("invalid route input")
	errUnknownStation    = errors.New("unknown station")
	errNoRoute           = errors.New("no rail route")
)

// routeResult は経路検索の結果テキストと乗換案内リンク生成に必要な情報を保持する。
type routeResult struct {
	text          string
	fromStation   string
	toStation     string
	departureTime time.Time
	arrivalTime   time.Time
}

type subStopHit struct {
	name    string
	arrival time.Time
}

// parseRouteInput はユーザー入力から出発駅名と出発日時を抽出する。
func parseRouteInput(text string, now time.Time, location *time.Location) (string, time.Time, error) {
	text = strings.TrimSpace(text)
	if isHelpCommand(text) {
		return "", time.Time{}, errHelpRequested
	}
	if text == "" || utf8.RuneCountInString(text) > maxStationLength || strings.Contains(text, "運行情報") {
		return "", time.Time{}, errInvalidRouteInput
	}
	now = now.In(location)

	if match := departureTimePattern.FindStringSubmatch(text); match != nil {
		origin := strings.TrimSpace(match[1])
		if origin == "" {
			return "", time.Time{}, errInvalidRouteInput
		}
		hour, err := strconv.Atoi(match[2])
		if err != nil {
			return "", time.Time{}, fmt.Errorf("parse matched departure hour: %w", err)
		}
		minute, err := strconv.Atoi(match[3])
		if err != nil {
			return "", time.Time{}, fmt.Errorf("parse matched departure minute: %w", err)
		}
		departureTime := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, location)
		if now.Hour() <= 1 && hour >= 22 {
			departureTime = departureTime.AddDate(0, 0, -1)
		}
		return origin, departureTime, nil
	}
	if invalidTimeSuffix.MatchString(text) {
		return "", time.Time{}, errInvalidRouteInput
	}

	return text, now, nil
}

func isHelpCommand(text string) bool {
	switch text {
	case "Bot", "ボット", "ぼっと", "Menu", "メニュー", "めにゅー":
		return true
	default:
		return false
	}
}

// parseSubDestinations はカンマまたは読点区切りの途中駅名一覧を正規化して返す。
func parseSubDestinations(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '、'
	})
	seen := make(map[string]struct{}, len(parts))
	result := make([]string, 0, len(parts))
	for _, p := range parts {
		name := normalizeStationName(p)
		if name == "" {
			continue
		}
		key := stationKey(name)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, name)
	}
	return result
}

// normalizeStationName は「日本語駅名 ローマ字」表記から末尾のアルファベット表記を除去する。
func normalizeStationName(name string) string {
	name = strings.TrimSpace(name)
	idx := strings.IndexByte(name, ' ')
	if idx <= 0 {
		return name
	}
	prefix := strings.TrimSpace(name[:idx])
	suffix := strings.TrimSpace(name[idx+1:])
	if prefix == "" || suffix == "" {
		return name
	}
	hasNonASCII := false
	for _, r := range prefix {
		if r > unicode.MaxASCII {
			hasNonASCII = true
			break
		}
	}
	if !hasNonASCII {
		return name
	}
	for _, r := range suffix {
		if !unicode.Is(unicode.Latin, r) && !unicode.IsDigit(r) && !unicode.IsSpace(r) && !strings.ContainsRune("-'’./()", r) {
			return name
		}
	}
	return prefix
}

// stationKey は駅名の照合用キー（ローマ字除去＋末尾の「駅」除去）を返す。
func stationKey(name string) string {
	return strings.TrimSuffix(normalizeStationName(name), "駅")
}

// replyForText は入力テキストから最速の鉄道経路を検索して返す。
func (bot *railBot) replyForText(ctx context.Context, text string, now time.Time) (routeResult, error) {
	origin, departureTime, err := parseRouteInput(text, now, bot.location)
	if err != nil {
		return routeResult{}, err
	}

	origins, err := bot.transitous.findStations(ctx, origin)
	if err != nil {
		return routeResult{}, err
	}

	destinations, err := bot.resolveDestination(ctx)
	if err != nil {
		return routeResult{}, err
	}

	var best routeResult
	var lastErr error
	for _, fromCoord := range origins {
		for _, toCoord := range destinations {
			itineraries, err := bot.transitous.planRoute(ctx, fromCoord, toCoord, departureTime)
			if err != nil {
				lastErr = err
				continue
			}
			candidate, ok := bot.summarizeItineraries(itineraries)
			if !ok {
				lastErr = errNoRoute
				continue
			}
			if isBetterRoute(candidate, best) {
				best = candidate
			}
		}
	}
	if !best.arrivalTime.IsZero() {
		return best, nil
	}
	if lastErr != nil {
		return routeResult{}, lastErr
	}
	return routeResult{}, errNoRoute
}

// resolveDestination は設定された到着駅名の STOP ID を解決し、結果をキャッシュする。
func (bot *railBot) resolveDestination(ctx context.Context) ([]string, error) {
	bot.destMu.RLock()
	if len(bot.destPlaces) > 0 {
		places := bot.destPlaces
		bot.destMu.RUnlock()
		return places, nil
	}
	bot.destMu.RUnlock()

	places, err := bot.transitous.findStations(ctx, bot.destination)
	if err != nil {
		return nil, err
	}

	bot.destMu.Lock()
	bot.destPlaces = places
	bot.destMu.Unlock()
	return places, nil
}

// isBetterRoute は到着時刻が早い経路を優先し、同着の場合は出発時刻が遅い（所要時間が短い）経路を優先する。
func isBetterRoute(candidate, current routeResult) bool {
	if current.arrivalTime.IsZero() {
		return true
	}
	if candidate.arrivalTime.Before(current.arrivalTime) {
		return true
	}
	return candidate.arrivalTime.Equal(current.arrivalTime) && candidate.departureTime.After(current.departureTime)
}

func (bot *railBot) summarizeItineraries(itineraries []transitItinerary) (routeResult, bool) {
	for _, itinerary := range itineraries {
		if route, ok := bot.summarizeItinerary(itinerary); ok {
			return route, true
		}
	}
	return routeResult{}, false
}

func (bot *railBot) summarizeItinerary(itinerary transitItinerary) (routeResult, bool) {
	var first, last *transitLeg
	var subHits []subStopHit
	recorded := make(map[string]struct{}, len(bot.subDestinations))

	recordSub := func(stop transitStop, fallbackArrival time.Time) {
		matched, ok := bot.matchSubDestination(stop)
		if !ok {
			return
		}
		key := stationKey(matched)
		if _, exists := recorded[key]; exists {
			return
		}
		arrival := stop.Arrival
		if arrival.IsZero() {
			arrival = fallbackArrival
		}
		if arrival.IsZero() {
			return
		}
		recorded[key] = struct{}{}
		subHits = append(subHits, subStopHit{name: matched, arrival: arrival})
	}

	for i := range itinerary.Legs {
		leg := &itinerary.Legs[i]
		if !isRailMode(leg.Mode) {
			continue
		}
		if first == nil {
			first = leg
		}
		last = leg
		if len(bot.subDestinations) > 0 {
			for _, stop := range leg.IntermediateStops {
				recordSub(stop, time.Time{})
			}
			recordSub(leg.To, leg.EndTime)
		}
	}

	if first == nil || first.StartTime.IsZero() || last.EndTime.IsZero() {
		return routeResult{}, false
	}

	startLocal := first.StartTime.In(bot.location)
	endLocal := last.EndTime.In(bot.location)
	fromName := normalizeStationName(first.From.Name)
	toName := normalizeStationName(last.To.Name)

	var b strings.Builder
	fmt.Fprintf(&b, "%s %s発\n", fromName, startLocal.Format("15:04"))
	for _, hit := range subHits {
		if hit.arrival.After(first.StartTime) && hit.arrival.Before(last.EndTime) {
			fmt.Fprintf(&b, "%s %s着\n", hit.name, hit.arrival.In(bot.location).Format("15:04"))
		}
	}
	fmt.Fprintf(&b, "%s %s着", toName, endLocal.Format("15:04"))

	return routeResult{
		text:          b.String(),
		fromStation:   fromName,
		toStation:     toName,
		departureTime: startLocal,
		arrivalTime:   endLocal,
	}, true
}

func (bot *railBot) matchSubDestination(stop transitStop) (string, bool) {
	if stop.Cancelled {
		return "", false
	}
	stopKey := stationKey(stop.Name)
	for _, sub := range bot.subDestinations {
		if stationKey(sub) == stopKey {
			return sub, true
		}
	}
	return "", false
}
