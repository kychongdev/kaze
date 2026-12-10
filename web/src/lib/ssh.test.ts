import { describe, expect, it } from "vitest"

import {
  EMPTY_LOGIN,
  INSTALL_STEPS,
  REPAIR_STEPS,
  accessBody,
  appendOutput,
  hostKeyFile,
  installSteps,
  outputLines,
  stepLabel,
  loginProblem,
  portOf,
  stepViews,
  targetProblem,
} from "./ssh"

const login = { ...EMPTY_LOGIN, host: "10.0.0.5", password: "secret" }

describe("stepViews", () => {
  it("shows every step waiting before anything happened", () => {
    expect(
      stepViews(INSTALL_STEPS, [], false).map((view) => view.state)
    ).toEqual([
      "waiting",
      "waiting",
      "waiting",
      "waiting",
      "waiting",
      "waiting",
    ])
  })

  it("marks done steps with their detail and the started one as running", () => {
    const views = stepViews(
      REPAIR_STEPS,
      [
        { step: "connect", done: false },
        { step: "connect", done: true, detail: "root@web:22" },
        { step: "check", done: false },
      ],
      false
    )

    expect(views.slice(0, 3)).toEqual([
      { step: "connect", state: "done", detail: "root@web:22" },
      { step: "check", state: "running" },
      { step: "copy", state: "waiting" },
    ])
  })

  it("marks the started step as the failed one when the run failed", () => {
    const views = stepViews(
      INSTALL_STEPS,
      [{ step: "connect", done: false }],
      true
    )

    expect(views[0].state).toBe("failed")
    expect(views[1].state).toBe("waiting")
  })
})

describe("the login form", () => {
  it("takes an empty port as 22 and refuses one that is not a port", () => {
    expect(portOf({ ...login, port: "" })).toBe(22)
    expect(portOf({ ...login, port: "2222" })).toBe(2222)
    expect(portOf({ ...login, port: "0" })).toBeNull()
    expect(portOf({ ...login, port: "70000" })).toBeNull()
    expect(portOf({ ...login, port: "22a" })).toBeNull()
  })

  it("says what is missing", () => {
    expect(targetProblem(EMPTY_LOGIN)).toBe("Give the server's address.")
    expect(targetProblem(login)).toBeNull()
    expect(loginProblem({ ...login, password: "" })).toBe(
      "Give the user's password."
    )
    expect(loginProblem({ ...login, method: "key" })).toBe(
      "Paste the private key."
    )
    expect(loginProblem({ ...login, user: " " })).toBe(
      "Give the user to log in as."
    )
    expect(loginProblem(login)).toBeNull()
  })
})

describe("accessBody", () => {
  it("sends only the chosen method's secret", () => {
    const body = accessBody(
      {
        ...login,
        host: " web-1 ",
        port: "2222",
        user: "deploy",
        privateKey: "left over",
        sudoPassword: "sudo",
      },
      "SHA256:abc"
    )

    expect(body).toEqual({
      host: "web-1",
      port: 2222,
      user: "deploy",
      password: "secret",
      sudo_password: "sudo",
      fingerprint: "SHA256:abc",
    })
  })

  it("sends a key and leaves out an empty passphrase", () => {
    const body = accessBody(
      { ...login, method: "key", privateKey: "KEY" },
      "SHA256:abc"
    )

    expect(body.private_key).toBe("KEY")
    expect(body.password).toBeUndefined()
    expect(body.passphrase).toBeUndefined()
    expect(body.sudo_password).toBeUndefined()
  })
})

describe("hostKeyFile", () => {
  it("names the file of each key type", () => {
    expect(hostKeyFile("ssh-ed25519")).toBe("/etc/ssh/ssh_host_ed25519_key.pub")
    expect(hostKeyFile("ecdsa-sha2-nistp256")).toBe(
      "/etc/ssh/ssh_host_ecdsa_key.pub"
    )
    expect(hostKeyFile("ssh-rsa")).toBe("/etc/ssh/ssh_host_rsa_key.pub")
  })
})

describe("the setup step", () => {
  it("comes after the check when the script runs", () => {
    expect(installSteps(true)).toEqual([
      "connect",
      "check",
      "setup",
      "copy",
      "enroll",
      "start",
      "wait",
    ])
    expect(installSteps(false)).toEqual(INSTALL_STEPS)
    expect(stepLabel("setup", false)).toBe("Run the setup script")
  })
})

describe("script output", () => {
  it("joins pieces that end mid-line and splits them into lines", () => {
    const output = appendOutput(
      appendOutput("", "Reading pack"),
      "ages\r\nDone\n"
    )

    expect(outputLines(output)).toEqual(["Reading packages", "Done"])
    expect(outputLines("")).toEqual([])
    expect(outputLines("50%\r100%")).toEqual(["50%", "100%"])
  })

  it("drops the oldest output when there is too much", () => {
    const output = appendOutput("a".repeat(200_000), "end")

    expect(output.length).toBe(200_000)
    expect(output.endsWith("end")).toBe(true)
  })
})
