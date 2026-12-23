resource "coderd_appearance" "this" {
  application_name = "Example Corp"
  logo_url         = "https://example.com/logo.svg"

  announcement_banners = [
    {
      message          = "Maintenance on Saturday. See the [status page](https://status.example.com)."
      background_color = "#004852"
    },
    {
      message          = "Coder is unavailable."
      background_color = "#D65D0F"
      enabled          = false
    },
  ]
}
