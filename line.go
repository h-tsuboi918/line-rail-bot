package main

import (
	"net/url"
	"strconv"
	"time"

	"github.com/line/line-bot-sdk-go/v8/linebot/messaging_api"
)

const jorudanSearchBase = "https://www.jorudan.co.jp/norikae/cgi/nori.cgi"

// jorudanSearchURL は出発駅・到着駅・出発日時からジョルダン乗換案内の検索URLを生成する。
func jorudanSearchURL(from, to string, departureTime time.Time) string {
	params := url.Values{
		"Sok":  {"1"},
		"eki1": {normalizeStationName(from)},
		"eki2": {normalizeStationName(to)},
		"Dym":  {departureTime.Format("200601")},
		"Ddd":  {departureTime.Format("02")},
		"Dhh":  {departureTime.Format("15")},
		"Dmn1": {strconv.Itoa(departureTime.Minute() / 10)},
		"Dmn2": {strconv.Itoa(departureTime.Minute() % 10)},
		"Cway": {"0"},
	}
	return jorudanSearchBase + "?" + params.Encode()
}

// routeCard は旧版と同じ CarouselTemplate 形式で経路検索結果を返す。
func routeCard(route routeResult) *messaging_api.TemplateMessage {
	const title = "乗換案内検索結果"
	detailURL := jorudanSearchURL(route.fromStation, route.toStation, route.departureTime)

	return &messaging_api.TemplateMessage{
		AltText: title,
		Template: &messaging_api.CarouselTemplate{
			Columns: []messaging_api.CarouselColumn{
				{
					Title: title,
					Text:  route.text,
					Actions: []messaging_api.ActionInterface{
						&messaging_api.UriAction{
							Label: "詳細情報",
							Uri:   detailURL,
						},
					},
				},
			},
		},
	}
}
