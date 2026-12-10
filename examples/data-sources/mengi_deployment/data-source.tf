data "mengi_deployment" "web" {
  id = "0b5f6a39-5d0e-4b8e-8a43-7c1d2e3f4a5b"
}

output "url" {
  value = data.mengi_deployment.web.endpoint_url
}
