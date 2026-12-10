terraform {
  required_providers {
    mengi = {
      source = "mengicloud/mengi"
    }
  }
}

# Reads the API key from MENGI_API_KEY.
provider "mengi" {}
