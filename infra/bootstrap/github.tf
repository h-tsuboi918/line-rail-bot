variable "github_repository" {
  type = string

  validation {
    condition     = can(regex("^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$", var.github_repository))
    error_message = "Use owner/repo format for the GitHub repository."
  }
}

variable "github_repository_id" {
  type = string

  validation {
    condition     = can(regex("^[0-9]+$", var.github_repository_id))
    error_message = "Use the numeric GitHub repository ID."
  }
}

resource "google_iam_workload_identity_pool" "destination_sync" {
  project                   = google_project.homebot.project_id
  workload_identity_pool_id = "github-destination"
  depends_on                = [google_project_service.api["iam.googleapis.com"]]
}

resource "google_iam_workload_identity_pool_provider" "destination_sync" {
  project                            = google_project.homebot.project_id
  workload_identity_pool_id          = google_iam_workload_identity_pool.destination_sync.workload_identity_pool_id
  workload_identity_pool_provider_id = "github-actions"
  attribute_mapping = {
    "google.subject"          = "assertion.sub"
    "attribute.repository_id" = "assertion.repository_id"
  }
  attribute_condition = "attribute.repository_id == '${var.github_repository_id}' && assertion.workflow_ref == '${var.github_repository}/.github/workflows/sync-destination.yml@refs/heads/main' && assertion.event_name == 'workflow_dispatch'"

  oidc {
    issuer_uri = "https://token.actions.githubusercontent.com"
  }
}

resource "google_secret_manager_secret_iam_member" "destination_sync" {
  for_each  = toset(["ROUTE_DESTINATION", "SUB_DESTINATIONS"])
  project   = google_project.homebot.project_id
  secret_id = google_secret_manager_secret.runtime[each.key].secret_id
  role      = "roles/secretmanager.secretVersionAdder"
  member    = "principalSet://iam.googleapis.com/${google_iam_workload_identity_pool.destination_sync.name}/attribute.repository_id/${var.github_repository_id}"
}

moved {
  from = google_secret_manager_secret_iam_member.destination_sync
  to   = google_secret_manager_secret_iam_member.destination_sync["ROUTE_DESTINATION"]
}

output "destination_wif_provider" {
  value = google_iam_workload_identity_pool_provider.destination_sync.name
}

# main ブランチへの push 時に GitHub Actions から Artifact Registry へイメージを push するための WIF 設定
resource "google_iam_workload_identity_pool" "deploy" {
  project                   = google_project.homebot.project_id
  workload_identity_pool_id = "github-deploy"
  depends_on                = [google_project_service.api["iam.googleapis.com"]]
}

resource "google_iam_workload_identity_pool_provider" "deploy" {
  project                            = google_project.homebot.project_id
  workload_identity_pool_id          = google_iam_workload_identity_pool.deploy.workload_identity_pool_id
  workload_identity_pool_provider_id = "github-actions"
  attribute_mapping = {
    "google.subject"          = "assertion.sub"
    "attribute.repository_id" = "assertion.repository_id"
  }
  attribute_condition = "attribute.repository_id == '${var.github_repository_id}' && assertion.workflow_ref == '${var.github_repository}/.github/workflows/deploy.yml@refs/heads/main' && (assertion.event_name == 'push' || assertion.event_name == 'workflow_dispatch')"

  oidc {
    issuer_uri = "https://token.actions.githubusercontent.com"
  }
}

resource "google_artifact_registry_repository_iam_member" "github_deploy_writer" {
  project    = google_artifact_registry_repository.homebot.project
  location   = google_artifact_registry_repository.homebot.location
  repository = google_artifact_registry_repository.homebot.name
  role       = "roles/artifactregistry.writer"
  member     = "principalSet://iam.googleapis.com/${google_iam_workload_identity_pool.deploy.name}/attribute.repository_id/${var.github_repository_id}"
}

resource "google_project_iam_member" "github_deploy_run_developer" {
  project = google_project.homebot.project_id
  role    = "roles/run.developer"
  member  = "principalSet://iam.googleapis.com/${google_iam_workload_identity_pool.deploy.name}/attribute.repository_id/${var.github_repository_id}"
}

resource "google_service_account_iam_member" "github_deploy_runtime_user" {
  service_account_id = google_service_account.runtime.name
  role               = "roles/iam.serviceAccountUser"
  member             = "principalSet://iam.googleapis.com/${google_iam_workload_identity_pool.deploy.name}/attribute.repository_id/${var.github_repository_id}"
}

output "deploy_wif_provider" {
  value = google_iam_workload_identity_pool_provider.deploy.name
}
