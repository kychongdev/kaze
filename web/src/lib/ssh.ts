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

/** What the login form holds. The port is text, as typed. */
export type SSHLogin = {
  host: string
  port: string
  user: string
  method: "password" | "key"
  password: string
  privateKey: string
  passphrase: string
  sudoPassword: string
}

export const EMPTY_LOGIN: SSHLogin = {
  host: "",
  port: "22",
  user: "root",
  method: "password",
  password: "",
  privateKey: "",
  passphrase: "",
  sudoPassword: "",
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

  if (login.method === "password" && login.password === "") {
    return "Give the user's password."
  }

  if (login.method === "key" && login.privateKey.trim() === "") {
    return "Paste the private key."
  }

  return null
}

/**
 * The body of a request that logs in. Only the chosen method's secret is
 * sent, and fields left empty are left out.
 */
export function accessBody(login: SSHLogin, fingerprint: string): SSHAccess {
  const body: SSHAccess = {
    host: login.host.trim(),
    port: portOf(login) ?? 22,
    user: login.user.trim(),
    fingerprint,
  }

  if (login.method === "password") {
    body.password = login.password
  } else {
    body.private_key = login.privateKey
    if (login.passphrase !== "") {
      body.passphrase = login.passphrase
    }
  }

  if (login.sudoPassword !== "") {
    body.sudo_password = login.sudoPassword
  }

  return body
}

/**
 * The file on the server that holds a host key of this type, for the user
 * to compare the fingerprint with.
 */
export function hostKeyFile(algorithm: string): string {
  if (algorithm === "ssh-ed25519") {
    return "/etc/ssh/ssh_host_ed25519_key.pub"
  }

  if (algorithm.startsWith("ecdsa-")) {
    return "/etc/ssh/ssh_host_ecdsa_key.pub"
  }

  return "/etc/ssh/ssh_host_rsa_key.pub"
}
