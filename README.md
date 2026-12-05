# line-rail-bot

LINE で出発駅と任意の時刻を受け取り、設定した到着駅までの鉄道経路の発着時刻を返す bot です。

| 環境変数 | 用途 |
|---|---|
| `LINE_CHANNEL_SECRET` | LINE チャネルシークレット |
| `LINE_CHANNEL_ACCESS_TOKEN` | LINE チャネルアクセストークン |
| `ROUTE_DESTINATION` | 到着駅の緯度と経度をカンマで区切った値 |
| `SUB_DESTINATION` | 任意の途中駅名。選んだ経路で停車するときに到着時刻を追加 |
| `PORT` | HTTP 待受ポート（省略時 `8080`） |

環境変数を設定して `go run .` で起動します。LINE の Webhook パスは `/line-rail-bot` です。

- `横浜` または `横浜 17:29` で経路を検索
- `メニュー` で入力例を表示

公共交通の経路は [Transitous](https://transitous.org/) を利用しています。[データの出典](https://transitous.org/sources/)・[© OpenStreetMap contributors](https://www.openstreetmap.org/copyright)
