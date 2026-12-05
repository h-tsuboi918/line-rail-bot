# line-rail-bot

LINE で出発駅と任意の時刻を受け取り、設定した到着駅までの鉄道経路の発着時刻を返す bot です。

## 主な機能

- **経路検索**：`横浜` または `横浜 17:29` のように駅名（＋任意時刻）を送ると、現在時刻または指定時刻以降の最速鉄道経路を LINE のカルーセルカードで返信します。
  - 同名の駅が複数路線・社局に分かれている場合は、複数候補から最も早く到着する経路を選択します。
  - `SUB_DESTINATIONS` を設定している場合、選ばれた経路がその手前で途中駅に停車するときに到着時刻をあわせて表示します（カンマ区切りで複数駅指定可）。
  - カードの **「詳細情報」** ボタンから、出発駅・到着駅・出発時刻を引き継いだジョルダン乗換案内の検索結果を開けます。
- **ヘルプ表示**：`メニュー` などを送ると入力例を返信します。

## 環境変数

| 環境変数 | 必須 | 用途 |
| --- | :---: | --- |
| `LINE_CHANNEL_SECRET` | 必須 | LINE チャネルシークレット（Webhook 署名検証に使用） |
| `LINE_CHANNEL_ACCESS_TOKEN` | 必須 | LINE チャネルアクセストークン |
| `ROUTE_DESTINATION` | 必須 | 到着駅名（緯度・経度のカンマ区切り指定も後方互換で対応） |
| `SUB_DESTINATIONS` | 任意 | 途中駅名（カンマ区切りで複数指定可）。選んだ経路で停車する場合に到着時刻を追加表示 |
| `PORT` | 任意 | HTTP 待受ポート（省略時 `8080`） |

## ローカル実行・テスト

```sh
# テスト・静的解析
go test ./...
go vet ./...

# 起動（LINE の Webhook パスは /line-rail-bot）
go run .
```

## インフラ・CI/CD

Google Cloud（Cloud Run / Artifact Registry / Secret Manager）への構築・デプロイ手順は [infra/README.md](infra/README.md) を参照してください。

- **CI**：PR・`main` push 時に Go のフォーマット・テスト・`go vet`・コンテナビルド（`.github/workflows/ci.yml`）および Terraform の `fmt`・`validate`（`.github/workflows/terraform.yml`）を実行します。
- **デプロイ**：
  - `main` push 時に GitHub Actions（`.github/workflows/deploy.yml`）が WIF 経由でコンテナイメージをビルド・push し、Cloud Run のイメージを自動更新します。
  - `infra/deploy` 配下のインフラ定義変更は HCP Terraform の VCS 連携で適用します。
- **依存関係更新**：Dependabot（`.github/dependabot.yml`）により Go / Docker / GitHub Actions / Terraform を週次チェック（3 日クールダウン）し、パッチ更新のみ CI 通過後に自動マージします。

## データ出典

公共交通の経路検索には [Transitous](https://transitous.org/) を利用しています。

- [Transitous データの出典](https://transitous.org/sources/)
- [© OpenStreetMap contributors](https://www.openstreetmap.org/copyright)
