import { describe, expect, it } from "vitest"

import { PROVIDERS, hostProblem, providerOf } from "./registries"

describe("providerOf", () => {
  it("knows the providers by their hosts", () => {
    expect(providerOf("docker.io").id).toBe("docker-hub")
    expect(providerOf("ghcr.io").id).toBe("github")
    expect(providerOf("registry.gitlab.com").id).toBe("gitlab")
    expect(providerOf("europe-west1-docker.pkg.dev").id).toBe("google")
    expect(providerOf("shop.azurecr.io").id).toBe("azure")
    expect(providerOf("quay.io").id).toBe("quay")
    expect(providerOf("registry.example.com:5000").id).toBe("other")
  })

  it("ends with Other", () => {
    expect(PROVIDERS[PROVIDERS.length - 1].id).toBe("other")
  })
})

describe("hostProblem", () => {
  it("takes hosts, with a port or a scheme", () => {
    expect(hostProblem("ghcr.io")).toBe("")
    expect(hostProblem("registry.example.com:5000")).toBe("")
    expect(hostProblem("https://ghcr.io/")).toBe("")
  })

  it("says why it refuses one", () => {
    expect(hostProblem(" ")).toMatch(/Enter the registry/)
    expect(hostProblem("https://user:secret@ghcr.io")).toMatch(/Only the host/)
    expect(hostProblem("ghcr.io/org/app")).toMatch(/Only the host/)
    expect(hostProblem("123456789012.dkr.ecr.eu-west-1.amazonaws.com")).toMatch(
      /Amazon ECR/
    )
  })
})
