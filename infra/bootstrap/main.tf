terraform {
  required_version = ">= 1.10.0"
  required_providers {
    google = {
      source  = "hashicorp/google"
      version = "~> 7.0"
    }
  }
}

provider "google" {
  project = var.project_id
}

variable "project_id" {
  type = string
}

variable "region" {
  type    = string
  default = "asia-northeast1"
}

variable "billing_account" {
  type = string
}

variable "hcp_organization_id" {
  type = string
  validation {
    condition     = can(regex("^org-[A-Za-z0-9]+$", var.hcp_organization_id))
    error_message = "Use the HCP Terraform organization ID (org-…)."
  }
}

variable "hcp_workspace_id" {
  type = string
  validation {
    condition     = can(regex("^ws-[A-Za-z0-9]+$", var.hcp_workspace_id))
    error_message = "Use the HCP Terraform workspace ID (ws-…)."
  }
}

locals {
  region = var.region
  secrets = toset([
    "LINE_CHANNEL_SECRET",
    "LINE_CHANNEL_ACCESS_TOKEN",
    "NORIKAE_API_KEY",
    "ROUTE_DESTINATION",
    "SUB_DESTINATION",
  ])
}

resource "google_project" "homebot" {
  project_id          = var.project_id
  name                = var.project_id
  billing_account     = var.billing_account
  auto_create_network = false
}

resource "google_project_service" "api" {
  for_each = toset([
    "artifactregistry.googleapis.com",
    "iam.googleapis.com",
    "iamcredentials.googleapis.com",
    "run.googleapis.com",
    "secretmanager.googleapis.com",
    "sts.googleapis.com",
  ])
  project            = google_project.homebot.project_id
  service            = each.value
  disable_on_destroy = false
}

resource "google_iam_workload_identity_pool" "hcp" {
  project                   = google_project.homebot.project_id
  workload_identity_pool_id = "hcp-terraform"
  depends_on                = [google_project_service.api["iam.googleapis.com"]]
}

resource "google_iam_workload_identity_pool_provider" "hcp" {
  project                            = google_project.homebot.project_id
  workload_identity_pool_id          = google_iam_workload_identity_pool.hcp.workload_identity_pool_id
  workload_identity_pool_provider_id = "hcp-terraform"
  attribute_mapping = {
    "google.subject"                      = "assertion.terraform_workspace_id"
    "attribute.terraform_organization_id" = "assertion.terraform_organization_id"
  }
  attribute_condition = "attribute.terraform_organization_id == '${var.hcp_organization_id}' && google.subject == '${var.hcp_workspace_id}'"

  oidc {
    issuer_uri = "https://app.terraform.io"
  }
}

resource "google_service_account" "deploy" {
  project    = google_project.homebot.project_id
  account_id = "homebot-terraform"
  depends_on = [google_project_service.api["iam.googleapis.com"]]
}

resource "google_service_account" "runtime" {
  project    = google_project.homebot.project_id
  account_id = "homebot-runtime"
  depends_on = [google_project_service.api["iam.googleapis.com"]]
}

resource "google_service_account_iam_member" "federation" {
  service_account_id = google_service_account.deploy.name
  role               = "roles/iam.workloadIdentityUser"
  member             = "principal://iam.googleapis.com/${google_iam_workload_identity_pool.hcp.name}/subject/${var.hcp_workspace_id}"
  depends_on         = [google_iam_workload_identity_pool_provider.hcp]
}

resource "google_project_iam_member" "deploy_run" {
  project = google_project.homebot.project_id
  role    = "roles/run.admin"
  member  = google_service_account.deploy.member
}

resource "google_service_account_iam_member" "deploy_runtime" {
  service_account_id = google_service_account.runtime.name
  role               = "roles/iam.serviceAccountUser"
  member             = google_service_account.deploy.member
}

resource "google_artifact_registry_repository" "homebot" {
  project       = google_project.homebot.project_id
  location      = local.region
  repository_id = "homebot"
  format        = "DOCKER"
  depends_on    = [google_project_service.api["artifactregistry.googleapis.com"]]
}

resource "google_artifact_registry_repository_iam_member" "deploy_reader" {
  project    = google_artifact_registry_repository.homebot.project
  location   = google_artifact_registry_repository.homebot.location
  repository = google_artifact_registry_repository.homebot.name
  role       = "roles/artifactregistry.reader"
  member     = google_service_account.deploy.member
}

resource "google_secret_manager_secret" "runtime" {
  for_each  = local.secrets
  project   = google_project.homebot.project_id
  secret_id = each.key
  replication {
    auto {}
  }
  depends_on = [google_project_service.api["secretmanager.googleapis.com"]]
}

resource "google_secret_manager_secret_iam_member" "runtime" {
  for_each  = google_secret_manager_secret.runtime
  project   = google_project.homebot.project_id
  secret_id = each.value.secret_id
  role      = "roles/secretmanager.secretAccessor"
  member    = google_service_account.runtime.member
}

output "hcp_environment_variables" {
  value = {
    TFC_GCP_PROVIDER_AUTH             = "true"
    TFC_GCP_WORKLOAD_PROVIDER_NAME    = google_iam_workload_identity_pool_provider.hcp.name
    TFC_GCP_RUN_SERVICE_ACCOUNT_EMAIL = google_service_account.deploy.email
  }
}

output "image_repository" {
  value = "${local.region}-docker.pkg.dev/${google_project.homebot.project_id}/${google_artifact_registry_repository.homebot.repository_id}/homebot"
}
