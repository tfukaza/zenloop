auto_auth {
  method "approle" {
    config = {
      role_id_file_path                   = "/bootstrap/role-id"
      secret_id_file_path                 = "/bootstrap/wrapped-secret-id"
      secret_id_response_wrapping_path    = "auth/approle/role/zenloop-mcp-github/secret-id"
      remove_secret_id_file_after_reading = false
    }
  }
}

template_config {
  static_secret_render_interval = "30s"
  exit_on_retry_failure         = true
}

template {
  contents             = "{{ with secret \"secret/data/zenloop/mcp/github-repository\" }}{{ .Data.data.token }}{{ end }}"
  destination          = "/rendered/github-token"
  perms                = "0600"
  backup               = false
  error_on_missing_key = true
}
