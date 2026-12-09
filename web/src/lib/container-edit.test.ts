import { describe, expect, it } from "vitest"

import type { ContainerDetails } from "@/api/queries"

import {
  canEditMounts,
  composeProjectOf,
  editOf,
  envRowsOf,
  envRowsProblem,
  envText,
  envTextProblem,
  formOf,
  isEmptyEdit,
  isMaxRetriesValid,
  isPublicAddress,
  mountProblem,
  portProblem,
  type EditForm,
} from "./container-edit"

const DETAILS: ContainerDetails = {
  Config: {
    Image: "nginx:1.27",
    Env: ["URL=postgres://a:b@c/d?x=1", "EMPTY="],
    Labels: { "com.docker.compose.project": "shop" },
  },
  HostConfig: {
    RestartPolicy: { Name: "on-failure", MaximumRetryCount: 3 },
    PortBindings: {
      "443/tcp": [{ HostIp: "", HostPort: "8443" }],
      "80/tcp": [
        { HostIp: "127.0.0.1", HostPort: "8080" },
        { HostIp: "::1", HostPort: "8080" },
      ],
      "53/udp": null,
    },
  },
  Mounts: [
    {
      Type: "volume",
      Name: "data",
      Source: "/var/lib/x",
      Destination: "/data",
      RW: true,
    },
    { Type: "bind", Source: "/etc/app", Destination: "/config", RW: false },
  ],
}

describe("formOf", () => {
  it("fills the form with what the container has", () => {
    expect(formOf(DETAILS)).toEqual({
      image: "nginx:1.27",
      env: [
        { name: "URL", value: "postgres://a:b@c/d?x=1" },
        { name: "EMPTY", value: "" },
      ],
      ports: [
        {
          containerPort: "80",
          protocol: "tcp",
          hostIp: "127.0.0.1",
          hostPort: "8080",
        },
        {
          containerPort: "80",
          protocol: "tcp",
          hostIp: "::1",
          hostPort: "8080",
        },
        { containerPort: "443", protocol: "tcp", hostIp: "", hostPort: "8443" },
      ],
      mounts: [
        { type: "volume", source: "data", target: "/data", readOnly: false },
        { type: "bind", source: "/etc/app", target: "/config", readOnly: true },
      ],
      restart: "on-failure",
      maxRetries: "3",
    })
  })

  it("takes missing parts as empty", () => {
    expect(formOf({})).toEqual({
      image: "",
      env: [],
      ports: [],
      mounts: [],
      restart: "no",
      maxRetries: "0",
    })
  })
})

describe("composeProjectOf and canEditMounts", () => {
  it("reads the Compose label", () => {
    expect(composeProjectOf(DETAILS)).toBe("shop")
    expect(composeProjectOf({})).toBe("")
  })

  it("refuses mounts the form cannot show", () => {
    expect(canEditMounts(DETAILS)).toBe(true)
    expect(
      canEditMounts({ Mounts: [{ Type: "tmpfs", Destination: "/run" }] })
    ).toBe(false)
  })
})

describe("the environment as text", () => {
  it("goes there and back", () => {
    const rows = [
      { name: "A", value: "1=2" },
      { name: "B", value: "" },
    ]

    expect(envText(rows)).toBe("A=1=2\nB=")
    expect(envRowsOf(envText(rows))).toEqual(rows)
  })

  it("skips blank lines", () => {
    expect(envRowsOf("\nA=1\n  \n")).toEqual([{ name: "A", value: "1" }])
  })

  it("names the line that is not NAME=value", () => {
    expect(envTextProblem("A=1\nB")).toBe("Line 2 is not NAME=value.")
    expect(envTextProblem("A=1\n=2")).toBe("Line 2 is not NAME=value.")
    expect(envTextProblem("A=1\nA=2")).toBe("A is set twice.")
    expect(envTextProblem("A=1\n")).toBe("")
  })

  it("checks the rows", () => {
    expect(envRowsProblem([{ name: "", value: "x" }])).toBe(
      "Every variable needs a name."
    )
    expect(envRowsProblem([{ name: "A=B", value: "" }])).toBe(
      "A=B has an = in its name."
    )
    expect(envRowsProblem([])).toBe("")
  })
})

describe("isPublicAddress", () => {
  it("keeps loopback addresses to the server", () => {
    expect(isPublicAddress("127.0.0.1")).toBe(false)
    expect(isPublicAddress("127.1.2.3")).toBe(false)
    expect(isPublicAddress("::1")).toBe(false)
    expect(isPublicAddress("0:0:0:0:0:0:0:1")).toBe(false)
    expect(isPublicAddress("::ffff:127.0.0.1")).toBe(false)
  })

  it("takes every other address as public", () => {
    expect(isPublicAddress("")).toBe(true)
    expect(isPublicAddress("0.0.0.0")).toBe(true)
    expect(isPublicAddress("10.0.0.5")).toBe(true)
    expect(isPublicAddress("localhost")).toBe(true)
  })
})

describe("the row checks", () => {
  it("checks ports", () => {
    const row = {
      containerPort: "80",
      protocol: "tcp" as const,
      hostIp: "",
      hostPort: "8080",
    }

    expect(portProblem(row)).toBe("")
    expect(portProblem({ ...row, containerPort: "0" })).not.toBe("")
    expect(portProblem({ ...row, hostPort: "70000" })).not.toBe("")
    expect(portProblem({ ...row, hostPort: "" })).not.toBe("")
  })

  it("checks mounts", () => {
    const row = {
      type: "bind" as const,
      source: "/srv",
      target: "/data",
      readOnly: false,
    }

    expect(mountProblem(row)).toBe("")
    expect(mountProblem({ ...row, source: "srv" })).not.toBe("")
    expect(mountProblem({ ...row, target: "data" })).not.toBe("")
    expect(mountProblem({ ...row, type: "volume", source: "data" })).toBe("")
    expect(mountProblem({ ...row, type: "volume", source: " " })).not.toBe("")
  })

  it("checks max retries", () => {
    expect(isMaxRetriesValid("0")).toBe(true)
    expect(isMaxRetriesValid("1000")).toBe(true)
    expect(isMaxRetriesValid("1001")).toBe(false)
    expect(isMaxRetriesValid("")).toBe(false)
  })
})

describe("editOf", () => {
  const before: EditForm = formOf(DETAILS)

  it("sends nothing when nothing changed", () => {
    expect(isEmptyEdit(editOf(before, structuredClone(before)))).toBe(true)
  })

  it("sends only the parts that changed", () => {
    const after = structuredClone(before)
    after.image = " nginx:1.28 "
    after.env[1] = { name: "EMPTY", value: "now" }

    expect(editOf(before, after)).toEqual({
      image: "nginx:1.28",
      env: ["URL=postgres://a:b@c/d?x=1", "EMPTY=now"],
    })
  })

  it("sends ports and mounts as the API writes them", () => {
    const after = structuredClone(before)
    after.ports = [
      {
        containerPort: "80",
        protocol: "udp",
        hostIp: " 127.0.0.1 ",
        hostPort: "9000",
      },
    ]
    after.mounts = [
      { type: "volume", source: "data", target: "/data", readOnly: true },
    ]

    expect(editOf(before, after)).toEqual({
      ports: [
        {
          container_port: 80,
          protocol: "udp",
          host_ip: "127.0.0.1",
          host_port: 9000,
        },
      ],
      mounts: [
        { type: "volume", source: "data", target: "/data", read_only: true },
      ],
    })
  })

  it("sends max retries with on-failure only", () => {
    const retries = { ...structuredClone(before), maxRetries: "5" }
    expect(editOf(before, retries)).toEqual({
      restart_policy: { name: "on-failure", max_retries: 5 },
    })

    const always = { ...structuredClone(before), restart: "always" as const }
    expect(editOf(before, always)).toEqual({
      restart_policy: { name: "always" },
    })

    const unchanged = { ...always, maxRetries: "9" }
    expect(editOf(always, unchanged)).toEqual({})
  })
})
