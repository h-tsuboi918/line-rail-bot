terraform {
  required_version = ">= 1.10.0"
  cloud {}

  required_providers {
    google = {
      source  = "hashicorp/google"
      version = "~> 7.0"
    }
  }
}

variable "project_id" {
  type = string
}

variable "region" {
  type    = string
  default = "asia-northeast1"
}

variable "image_digest" {
  type = string
  validation {
    condition     = can(regex("^sha256:[0-9a-f]{64}$", var.image_digest))
    error_message = "Specify the pushed image digest (sha256:…)."
  }
}

variable "secret_versions" {
  type = object({
    LINE_CHANNEL_SECRET       = number
    LINE_CHANNEL_ACCESS_TOKEN = number
    ROUTE_DESTINATION         = number
    SUB_DESTINATIONS          = number
  })
  default = {
    LINE_CHANNEL_SECRET       = 1
    LINE_CHANNEL_ACCESS_TOKEN = 1
    ROUTE_DESTINATION         = 1
    SUB_DESTINATIONS          = 1
  }
}

locals {
  region = var.region
}

provider "google" {
  project = var.project_id
  region  = local.region
}

resource "google_cloud_run_v2_service" "homebot" {
  name                 = "homebot"
  location             = local.region
  ingress              = "INGRESS_TRAFFIC_ALL"
  invoker_iam_disabled = true

  scaling {
    min_instance_count = 0
    max_instance_count = 2
  }

  template {
    service_account                  = "homebot-runtime@${var.project_id}.iam.gserviceaccount.com"
    timeout                          = "60s"
    max_instance_request_concurrency = 1

    containers {
      image = "${local.region}-docker.pkg.dev/${var.project_id}/homebot/homebot@${var.image_digest}"

      resources {
        limits = {
          cpu    = "1"
          memory = "1Gi"
        }
        cpu_idle = true
      }

      dynamic "env" {
        for_each = var.secret_versions
        content {
          name = env.key
          value_source {
            secret_key_ref {
              secret  = env.key
              version = tostring(env.value)
            }
          }
        }
      }
    }
  }

  lifecycle {
    # アプリのイメージ更新は GitHub Actions (deploy.yml) で行うため、Terraform 側の変更検知対象から除外する。
    ignore_changes = [
      template[0].containers[0].image,
      client,
      client_version,
    ]
  }
}

output "webhook_url" {
  value = "${google_cloud_run_v2_service.homebot.uri}/line-rail-bot"
}
