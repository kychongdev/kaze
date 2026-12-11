/**
 * The registries a login can be kept for, and what each calls its two
 * fields. Choosing one only helps with typing: Kaze stores a host, a
 * username and a password whatever the provider.
 */
export type Provider = {
  id: string
  label: string
  /** The host, when the provider has one fixed host. */
  host?: string
  /** An example host, when the person types it. */
  hostPlaceholder?: string
  /** A username every login of the provider has. */
  username?: string
  usernameLabel: string
  usernameHelp: string
  passwordLabel: string
  passwordHelp: string
  /** The password is a file, such as a JSON key, so it takes many lines. */
  isPasswordFile?: boolean
}

export const PROVIDERS: Provider[] = [
  {
    id: "docker-hub",
    label: "Docker Hub",
    host: "docker.io",
    usernameLabel: "Docker ID",
    usernameHelp: "The account name, not its email address.",
    passwordLabel: "Access token",
    passwordHelp:
      "A personal access token with read-only access, from Account settings, Personal access tokens.",
  },
  {
    id: "github",
    label: "GitHub",
    host: "ghcr.io",
    usernameLabel: "GitHub user name",
    usernameHelp: "The user the token belongs to.",
    passwordLabel: "Personal access token",
    passwordHelp:
      "A personal access token (classic) with only read:packages. Fine-grained tokens do not work with ghcr.io.",
  },
  {
    id: "gitlab",
    label: "GitLab",
    hostPlaceholder: "registry.gitlab.com",
    usernameLabel: "Deploy token name or user name",
    usernameHelp:
      "The name of a deploy token, or the user of a personal access token.",
    passwordLabel: "Token",
    passwordHelp:
      "A deploy token, or a personal access token with only read_registry.",
  },
  {
    id: "digitalocean",
    label: "DigitalOcean",
    host: "registry.digitalocean.com",
    usernameLabel: "API token",
    usernameHelp: "An API token with read access to the registry.",
    passwordLabel: "API token, again",
    passwordHelp: "DigitalOcean takes the same token as user and password.",
  },
  {
    id: "google",
    label: "Google Artifact Registry",
    hostPlaceholder: "europe-west1-docker.pkg.dev",
    username: "_json_key",
    usernameLabel: "Username",
    usernameHelp: "Always _json_key for a service account key.",
    passwordLabel: "Service account key",
    passwordHelp:
      "The whole JSON key file of a service account with only Artifact Registry Reader.",
    isPasswordFile: true,
  },
  {
    id: "azure",
    label: "Azure Container Registry",
    hostPlaceholder: "myregistry.azurecr.io",
    usernameLabel: "Service principal ID or token name",
    usernameHelp: "A service principal, or a repository-scoped token.",
    passwordLabel: "Secret or token password",
    passwordHelp:
      "Give it only AcrPull. A password from az acr login runs out in three hours and does not work here.",
  },
  {
    id: "quay",
    label: "Quay",
    host: "quay.io",
    usernameLabel: "Robot account",
    usernameHelp: "Written organization+name.",
    passwordLabel: "Robot token",
    passwordHelp: "The robot's token, with read permission only.",
  },
  {
    id: "other",
    label: "Other",
    hostPlaceholder: "registry.example.com:5000",
    usernameLabel: "Username",
    usernameHelp: "A user or robot account of the registry.",
    passwordLabel: "Password or token",
    passwordHelp: "Use a token that can only read where the registry has one.",
  },
]

const OTHER = PROVIDERS[PROVIDERS.length - 1]

/** The provider a stored host belongs to, or "Other". */
export function providerOf(host: string): Provider {
  const name = host.toLowerCase()

  const fixed = PROVIDERS.find((provider) => provider.host === name)
  if (fixed) {
    return fixed
  }

  if (name === "registry.gitlab.com") {
    return PROVIDERS.find((provider) => provider.id === "gitlab") ?? OTHER
  }

  if (name.endsWith("-docker.pkg.dev")) {
    return PROVIDERS.find((provider) => provider.id === "google") ?? OTHER
  }

  if (name.endsWith(".azurecr.io")) {
    return PROVIDERS.find((provider) => provider.id === "azure") ?? OTHER
  }

  return OTHER
}

/** Why a host cannot be kept, or "" when it can. */
export function hostProblem(host: string): string {
  const name = host.trim().toLowerCase()

  if (name === "") {
    return "Enter the registry's host, such as ghcr.io."
  }

  if (/\.dkr\.ecr\.[a-z0-9-]+\.amazonaws\.com$/.test(name)) {
    return "Amazon ECR logins run out after 12 hours, so Kaze cannot keep one yet."
  }

  const isUrl = /^https?:\/\/[^/@]+\/?$/.test(name)
  if (name.includes("@") || (name.includes("/") && !isUrl)) {
    return "Only the host, with a port if it has one: no path and no user name."
  }

  return ""
}
