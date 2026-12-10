import type { Schemas } from "@/api/client"

export type SSHAccess = Schemas["SSHAccess"]
export type SSHStep = Schemas["SSHStep"]
export type SSHStepName = SSHStep["step"]

/** The steps of an install, in the order Kaze runs them. */
export const INSTALL_STEPS: SSHStepName[] = [
  "connect",
  "check",
  "copy",
  "enroll",
  "start",
  "wait",
]

/** The steps of an install that runs the setup script first. */
export function installSteps(withSetup: boolean): SSHStepName[] {
  return withSetup
    ? ["connect", "check", "setup", "copy", "enroll", "start", "wait"]
    : INSTALL_STEPS
}

/** A repair keeps the server's credential, so it does not join Kaze again. */
export const REPAIR_STEPS: SSHStepName[] = [
  "connect",
  "check",
  "copy",
  "start",
  "wait",
]

export function stepLabel(step: SSHStepName, isRepair: boolean): string {
  switch (step) {
    case "connect":
      return "Log in"
    case "check":
      return "Check the server"
    case "setup":
      return "Run the setup script"
    case "copy":
      return "Copy the agent"
    case "enroll":
      return "Join Kaze"
    case "start":
      return isRepair ? "Restart the agent" : "Start the agent"
    case "wait":
      return "Wait for the agent to connect"
  }
}

export type StepState = "waiting" | "running" | "done" | "failed"

export type StepView = {
  step: SSHStepName
  state: StepState
  detail?: string
}

/**
 * What each step of a run is at, from the step events received so far.
 * When the run failed, the step that had started and not ended is the one
 * that failed.
 */
export function stepViews(
  order: SSHStepName[],
  events: SSHStep[],
  hasFailed: boolean
): StepView[] {
  return order.map((step) => {
    const last = events.findLast((event) => event.step === step)

    if (last === undefined) {
      return { step, state: "waiting" }
    }

    if (last.done) {
      return { step, state: "done", detail: last.detail }
    }

    return { step, state: hasFailed ? "failed" : "running" }
  })
}

/**
 * What the login form holds. The port is text, as typed. Kaze logs in
 * with a key only, and never sends a password to the server.
 */
export type SSHLogin = {
  host: string
  port: string
  user: string
  privateKey: string
  passphrase: string
}

export const EMPTY_LOGIN: SSHLogin = {
  host: "",
  port: "22",
  user: "root",
  privateKey: "",
  passphrase: "",
}

/** The port as a number, or null when it is not one. */
export function portOf(login: SSHLogin): number | null {
  const text = login.port.trim()
  if (text === "") {
    return 22
  }

  if (!/^\d+$/.test(text)) {
    return null
  }

  const port = Number(text)

  return port >= 1 && port <= 65535 ? port : null
}

/** Why the address cannot be used yet, or null when it can. */
export function targetProblem(login: SSHLogin): string | null {
  if (login.host.trim() === "") {
    return "Give the server's address."
  }

  if (portOf(login) === null) {
    return "The port is a number from 1 to 65535."
  }

  return null
}

/** Why the login cannot be used yet, or null when it can. */
export function loginProblem(login: SSHLogin): string | null {
  const target = targetProblem(login)
  if (target !== null) {
    return target
  }

  if (login.user.trim() === "") {
    return "Give the user to log in as."
  }

  if (login.privateKey.trim() === "") {
    return "Paste the private key."
  }

  return null
}

/** Where the host key was read: the address it belongs to. */
export type SSHTarget = { host: string; port: number }

/** The address the form names now. */
export function targetOf(login: SSHLogin): SSHTarget {
  return { host: login.host.trim(), port: portOf(login) ?? 22 }
}

/**
 * The body of a request that logs in. The address is the one the host key
 * was read from, not what the form says now: the form could have changed
 * while the key was being read. An empty passphrase is left out.
 */
export function accessBody(
  login: SSHLogin,
  target: SSHTarget,
  fingerprint: string
): SSHAccess {
  const body: SSHAccess = {
    host: target.host,
    port: target.port,
    user: login.user.trim(),
    private_key: login.privateKey,
    fingerprint,
  }

  if (login.passphrase !== "") {
    body.passphrase = login.passphrase
  }

  return body
}

/**
 * The file on the server that holds a host key of this type, for the user
 * to compare the fingerprint with.
 */
/** The most of a script's output the dialog keeps, in characters. */
const MAX_OUTPUT = 200_000

/**
 * Adds a piece of output to what was printed so far. When it grows too
 * long the oldest part goes, so a script that prints without end does not
 * slow the page.
 */
export function appendOutput(output: string, piece: string): string {
  const all = output + piece

  return all.length > MAX_OUTPUT ? all.slice(all.length - MAX_OUTPUT) : all
}

/** Output as lines. A carriage return ends a line too. */
export function outputLines(output: string): string[] {
  if (output === "") {
    return []
  }

  const lines = output.split(/\r\n|\n|\r/)
  // Output that ends with a line break has no line after it.
  if (lines[lines.length - 1] === "") {
    lines.pop()
  }

  return lines
}

/** A script to start from: Debian or Ubuntu, packages upgraded, Docker. */
export const EXAMPLE_SETUP_SCRIPT = `#!/bin/sh
# Runs as root on a new server before Kaze installs its agent.
set -eu

if ! command -v apt-get >/dev/null 2>&1; then
  echo "This script is for Debian and Ubuntu." >&2
  exit 1
fi

export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get -y -o Dpkg::Options::=--force-confold upgrade

# The official script installs Docker and its Compose plugin.
if ! command -v docker >/dev/null 2>&1; then
  apt-get -y install ca-certificates curl
  curl -fsSL https://get.docker.com | sh
fi
`

export function hostKeyFile(algorithm: string): string {
  if (algorithm === "ssh-ed25519") {
    return "/etc/ssh/ssh_host_ed25519_key.pub"
  }

  if (algorithm.startsWith("ecdsa-")) {
    return "/etc/ssh/ssh_host_ecdsa_key.pub"
  }

  return "/etc/ssh/ssh_host_rsa_key.pub"
}
