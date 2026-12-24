resource "coderd_ai_gateway_key" "standalone" {
  // To rotate the key, change the name.
  name = "standalone-1"

  lifecycle {
    create_before_destroy = true
  }
}

resource "kubernetes_secret_v1" "ai_gateway_key" {
  metadata {
    name      = "coder-ai-gateway-key"
    namespace = "coder-ai-gateway"
  }

  data = {
    key = coderd_ai_gateway_key.standalone.key
  }
}

resource "helm_release" "ai_gateway" {
  name       = "ai-gateway"
  namespace  = "coder-ai-gateway"
  repository = "oci://ghcr.io/coder/chart"
  chart      = "coder-ai-gateway"

  values = [yamlencode({
    coder = {
      env = [{ name = "CODER_URL", value = "https://coder.example.com" }]
      // A new key changes this annotation, which restarts the gateway.
      podAnnotations = { "ai-gateway-key-id" = coderd_ai_gateway_key.standalone.id }
    }
    aigateway = {
      keySecret = { name = kubernetes_secret_v1.ai_gateway_key.metadata[0].name }
    }
  })]
}
