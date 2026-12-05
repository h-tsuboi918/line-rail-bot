# Google Cloud へのデプロイ

プロジェクト固有の値（GCP プロジェクト ID、リージョン、HCP Terraform の組織・ワークスペース名、GitHub リポジトリ情報）は Terraform 変数および GitHub Repository Variables / Secrets で管理します。デフォルトリージョンは東京（`asia-northeast1`）です。

Cloud Run はリクエストベース課金、最小 0 インスタンス、1 インスタンスにつき同時 1 リクエストで動かします。Webhook の署名検証、Transitous の経路検索、LINE 返信をリクエスト中に行います。Cloud Run の HTTPS エンドポイントを公開し、アプリで LINE 署名を検証します。LINE の返信トークンには時間制限があるため、初回起動を含めて実際の応答時間を切り替え時に確認します。

| 操作 | 実行者 |
| --- | --- |
| プロジェクト新設と請求先の紐付け、API、WIF、サービスアカウントと IAM、Artifact Registry、Secret Manager のシークレット枠 | 個人 Google アカウントの ADC で `infra/bootstrap` を適用 |
| LINE の秘密のバージョン投入 | ローカルの個人アカウント |
| 到着駅シークレットのバージョン追加 | GitHub Actions（`sync-destination.yml`）が専用 WIF で同期 |
| イメージのビルド・push と Cloud Run イメージ更新 | GitHub Actions（`deploy.yml`）が `main` push 時に専用 WIF で Artifact Registry へ push し、Cloud Run のイメージを更新 |
| Cloud Run のインフラ構成（CPU/メモリ/Secret/IAM 等） | HCP Terraform の VCS 連携（`infra/deploy`）が WIF で `homebot-terraform` SA を使用して適用（イメージ差し替えは `ignore_changes`） |
| Webhook URL の登録と疎通確認 | LINE Developers コンソールを操作する担当者 |

## 1. 個人アカウントで初期構築

HCP Terraform に Remote ワークスペースを作成し、Organization Settings の組織 ID（`org-…`）とワークスペース ID（`ws-…`）を控えます。WIF の信頼先をこの組織とワークスペースの ID に限定します。

Google Cloud の個人アカウントにはプロジェクト作成権限と、対象の請求先をプロジェクトに紐付ける権限が必要です。以下はリポジトリルートで実行します。

```sh
gcloud auth login
gcloud auth application-default login
gcloud billing accounts list --filter=open=true

export TF_VAR_project_id='<GCP プロジェクト ID>'
export TF_VAR_region='asia-northeast1'
export TF_VAR_billing_account='<請求先アカウント ID>'
export TF_VAR_hcp_organization_id='org-…'
export TF_VAR_hcp_workspace_id='ws-…'
export TF_VAR_github_repository='<GitHub オーナー>/<リポジトリ名>'
export TF_VAR_github_repository_id='<GitHub リポジトリの数値 ID>'

terraform -chdir=infra/bootstrap init
terraform -chdir=infra/bootstrap plan -out=bootstrap.tfplan
terraform -chdir=infra/bootstrap apply bootstrap.tfplan
terraform -chdir=infra/bootstrap output hcp_environment_variables
terraform -chdir=infra/bootstrap output -raw destination_wif_provider
terraform -chdir=infra/bootstrap output -raw deploy_wif_provider
```

bootstrap の state はローカルで管理します。次回の変更に備えて、同じ state をアクセス制限のある場所に保管します。

各シークレットに既存の値を 1 件ずつ登録します。対話入力は Bash を使います。

```bash
for secret in LINE_CHANNEL_SECRET LINE_CHANNEL_ACCESS_TOKEN; do
  read -rs -p "${secret}: " secret_value
  printf '\n'
  printf '%s' "$secret_value" |
    gcloud secrets versions add "$secret" --project="${TF_VAR_project_id}" --data-file=-
  unset secret_value
done
```

## 2. GitHub リポジトリ設定と到着駅の同期

GitHub リポジトリの **Settings > Secrets and variables > Actions** に以下を登録します。

### Repository variables

| 変数名 | 内容 |
| --- | --- |
| `GCP_REGION` | デプロイ先リージョン（例: `asia-northeast1`） |

### Repository secrets

| シークレット名 | 内容 |
| --- | --- |
| `GCP_PROJECT_ID` | GCP プロジェクト ID（Actions ログでマスクするため Secrets で管理） |
| `GCP_DESTINATION_WIF_PROVIDER` | bootstrap の `destination_wif_provider` 出力 |
| `GCP_DEPLOY_WIF_PROVIDER` | bootstrap の `deploy_wif_provider` 出力 |
| `ROUTE_DESTINATION` | 到着駅名（緯度・経度の `lat,lon` 指定も可） |
| `SUB_DESTINATIONS` | 途中駅名（1 行、カンマ区切りで複数指定可。選んだ経路で停車する場合に到着時刻を表示） |

`main` で **Sync route destination** を実行し、対象シークレットを選びます。ワークフローの権限は、両方の目的地シークレットへのバージョン追加に限定されています。

## 3. HCP Terraform の VCS 連携とデプロイ

HCP Terraform ワークスペースで **Settings > Version Control** からこの GitHub リポジトリを接続し、**Terraform Working Directory** に `infra/deploy` を設定します。

ワークスペース変数には以下を登録します。

- **Environment variables**：`hcp_environment_variables` 出力の 3 項目
- **Terraform variables**：`project_id`（GCP プロジェクト ID）、`image_digest`（push 済みの `sha256:…`）。初回投入した秘密のバージョンが 1 以外の場合は `secret_versions` も指定

`main` ブランチへ push される（または **Deploy** ワークフローを手動実行する）と、GitHub Actions が `linux/amd64` コンテナイメージをビルドして Artifact Registry へ push し、そのまま `gcloud run services update` で Cloud Run のイメージを更新します。`infra/deploy` 配下のインフラ定義変更は HCP Terraform の VCS 連携により自動で検知・適用されます（イメージ変更は `ignore_changes` のため競合しません）。

ローカルから手動でデプロイ・出力確認する場合は以下を実行します。

```sh
terraform login
(
  export TF_CLOUD_ORGANIZATION='<HCP 組織名>'
  export TF_WORKSPACE='<HCP ワークスペース名>'
  terraform -chdir=infra/deploy init
  terraform -chdir=infra/deploy apply \
    -var="project_id=<GCP プロジェクト ID>" \
    -var="image_digest=<sha256:...>"
  terraform -chdir=infra/deploy output -raw webhook_url
)
```

## 4. LINE の Webhook を切り替える手順

1. LINE Developers コンソールで対象チャネルの **Messaging API** タブを開き、現在の Webhook URL と利用設定を控える。
2. **Webhook URL** に `webhook_url` 出力（末尾は `/line-rail-bot`）を登録する。旧パス `/homebot` も切り替え中は利用できます。
3. **Verify** を実行し、成功したら **Use webhook** を有効にする。
4. LINE から「メニュー」「横浜 17:29」を送り、入力例と経路の返信を確認する。失敗時は Cloud Run のリクエストログとアプリログを確認する。切り戻す場合は、控えた URL と利用設定を復元する。

参考資料

- [Cloud Run の課金設定](https://docs.cloud.google.com/run/docs/configuring/billing-settings)
- [HCP Terraform の Google Cloud 動的認証](https://developer.hashicorp.com/terraform/cloud-docs/dynamic-provider-credentials/gcp-configuration)
- [LINE の Webhook URL 検証](https://developers.line.biz/ja/docs/messaging-api/verify-webhook-url/)
