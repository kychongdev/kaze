import type { Schemas } from "@/api/client"
import type { ContainerDetails } from "@/api/queries"
import { splitEnvEntry } from "@/lib/environment"

export type EnvRow = { name: string; value: string }

export const PROTOCOLS = ["tcp", "udp", "sctp"] as const
export type Protocol = (typeof PROTOCOLS)[number]

/** One published port. Numbers stay text while they are being typed. */
export type PortRow = {
  containerPort: string
  protocol: Protocol
  hostIp: string
  hostPort: string
}

export const MOUNT_TYPES = ["volume", "bind"] as const
export type MountType = (typeof MOUNT_TYPES)[number]

export type MountRow = {
  type: MountType
  source: string
  target: string
  readOnly: boolean
}

export const RESTART_NAMES = [
  "no",
  "always",
  "unless-stopped",
  "on-failure",
] as const
export type RestartName = (typeof RESTART_NAMES)[number]

/** The settings of a container that the Edit form changes. */
export type EditForm = {
  image: string
  env: EnvRow[]
  ports: PortRow[]
  mounts: MountRow[]
  restart: RestartName
  maxRetries: string
}

export type ContainerEdit = Schemas["ContainerEdit"]

/** The Compose project a container belongs to, or "" for none. */
export function composeProjectOf(details: ContainerDetails): string {
  return details.Config?.Labels?.["com.docker.compose.project"] ?? ""
}

/**
 * Whether the form can show every mount. A tmpfs or another kind of mount
 * would be dropped by an edit of the mounts, so the mounts are then shown
 * but not changed.
 */
export function canEditMounts(details: ContainerDetails): boolean {
  return (details.Mounts ?? []).every(
    (mount) => mount.Type === "volume" || mount.Type === "bind"
  )
}

/** The form filled in with what the container has now. */
export function formOf(details: ContainerDetails): EditForm {
  const env = (details.Config?.Env ?? []).map((entry) => {
    const { name, value } = splitEnvEntry(entry)

    return { name, value: value ?? "" }
  })

  const ports = Object.entries(details.HostConfig?.PortBindings ?? {})
    .flatMap(([key, bindings]) => {
      const [port, protocol = "tcp"] = key.split("/")

      return (bindings ?? []).map((binding) => ({
        containerPort: port ?? "",
        protocol: toProtocol(protocol),
        hostIp: binding.HostIp ?? "",
        hostPort: binding.HostPort ?? "",
      }))
    })
    .sort(
      (a, b) =>
        Number(a.containerPort) - Number(b.containerPort) ||
        Number(a.hostPort) - Number(b.hostPort)
    )

  const mounts = (details.Mounts ?? []).flatMap((mount): MountRow[] =>
    mount.Type === "volume" || mount.Type === "bind"
      ? [
          {
            type: mount.Type,
            // A volume is named by its name, a bind mount by its path.
            source: (mount.Type === "volume" ? mount.Name : mount.Source) ?? "",
            target: mount.Destination ?? "",
            readOnly: mount.RW === false,
          },
        ]
      : []
  )

  const policy = details.HostConfig?.RestartPolicy

  return {
    image: details.Config?.Image ?? "",
    env,
    ports,
    mounts,
    restart: toRestartName(policy?.Name),
    maxRetries: String(policy?.MaximumRetryCount ?? 0),
  }
}

function toProtocol(value: string): Protocol {
  return PROTOCOLS.find((protocol) => protocol === value) ?? "tcp"
}

function toRestartName(value: string | undefined): RestartName {
  return RESTART_NAMES.find((name) => name === value) ?? "no"
}

/** The environment as "NAME=value" lines, for editing as text. */
export function envText(rows: EnvRow[]): string {
  return rows.map((row) => `${row.name}=${row.value}`).join("\n")
}

/** The rows of a "NAME=value" text. Blank lines are skipped. */
export function envRowsOf(text: string): EnvRow[] {
  return text
    .split("\n")
    .filter((line) => line.trim() !== "")
    .map((line) => {
      const { name, value } = splitEnvEntry(line)

      return { name, value: value ?? "" }
    })
}

/** Why a "NAME=value" text cannot be used, or "" when it can. */
export function envTextProblem(text: string): string {
  const lines = text.split("\n")
  const index = lines.findIndex(
    (line) => line.trim() !== "" && line.indexOf("=") <= 0
  )

  return index === -1
    ? envRowsProblem(envRowsOf(text))
    : `Line ${index + 1} is not NAME=value.`
}

/** Why the environment cannot be used, or "" when it can. */
export function envRowsProblem(rows: EnvRow[]): string {
  const seen = new Set<string>()

  for (const row of rows) {
    if (row.name === "") {
      return "Every variable needs a name."
    }

    if (row.name.includes("=")) {
      return `${row.name} has an = in its name.`
    }

    if (seen.has(row.name)) {
      return `${row.name} is set twice.`
    }

    seen.add(row.name)
  }

  return ""
}

/** Whether a value can be edited as one line of text. */
export function fitsOnALine(rows: EnvRow[]): boolean {
  return rows.every((row) => !row.value.includes("\n"))
}

/**
 * Whether other machines can reach a port bound to this address. As in the
 * API: only a loopback address keeps a port to the server itself, and an
 * empty address is Docker's default, every address.
 */
export function isPublicAddress(hostIp: string): boolean {
  const address = hostIp.trim().toLowerCase()
  const ipv4 = address.replace(/^::ffff:/, "")

  if (/^127(\.\d{1,3}){3}$/.test(ipv4)) {
    return false
  }

  return address !== "::1" && !/^(0{1,4}:){7}0{0,3}1$/.test(address)
}

function isPortNumber(text: string, lowest: number): boolean {
  const value = Number(text)

  return /^\d+$/.test(text) && value >= lowest && value <= 65535
}

/** Why a port row cannot be used, or "" when it can. */
export function portProblem(row: PortRow): string {
  if (!isPortNumber(row.containerPort, 1)) {
    return "The container port is a number from 1 to 65535."
  }

  if (!isPortNumber(row.hostPort, 1)) {
    return "The server port is a number from 1 to 65535."
  }

  return ""
}

/** Why a mount row cannot be used, or "" when it can. */
export function mountProblem(row: MountRow): string {
  if (row.source.trim() === "") {
    return row.type === "volume"
      ? "A volume mount needs the volume's name."
      : "A bind mount needs a path on the server."
  }

  if (row.type === "bind" && !row.source.startsWith("/")) {
    return "The path on the server starts with /."
  }

  if (!row.target.startsWith("/")) {
    return "The path in the container starts with /."
  }

  return ""
}

/** Whether "max retries" is a number the API takes. */
export function isMaxRetriesValid(text: string): boolean {
  return /^\d+$/.test(text) && Number(text) <= 1000
}

/**
 * The request that changes a container from `before` to `after`. Only the
 * parts that changed are sent: a part left out keeps what the container
 * has, and the audit log names the parts that were sent.
 */
export function editOf(before: EditForm, after: EditForm): ContainerEdit {
  const edit: ContainerEdit = {}
  const image = after.image.trim()

  if (image !== before.image) {
    edit.image = image
  }

  if (!isSame(before.env, after.env)) {
    edit.env = after.env.map((row) => `${row.name}=${row.value}`)
  }

  if (!isSame(before.ports, after.ports)) {
    edit.ports = after.ports.map((row) => ({
      container_port: Number(row.containerPort),
      protocol: row.protocol,
      host_ip: row.hostIp.trim(),
      host_port: Number(row.hostPort),
    }))
  }

  if (!isSame(before.mounts, after.mounts)) {
    edit.mounts = after.mounts.map((row) => ({
      type: row.type,
      source: row.source.trim(),
      target: row.target.trim(),
      read_only: row.readOnly,
    }))
  }

  const isRestartChanged =
    before.restart !== after.restart ||
    (after.restart === "on-failure" && before.maxRetries !== after.maxRetries)

  if (isRestartChanged) {
    edit.restart_policy =
      after.restart === "on-failure"
        ? { name: after.restart, max_retries: Number(after.maxRetries) }
        : { name: after.restart }
  }

  return edit
}

/** Whether an edit changes nothing. */
export function isEmptyEdit(edit: ContainerEdit): boolean {
  return Object.keys(edit).length === 0
}

function isSame(a: unknown, b: unknown): boolean {
  return JSON.stringify(a) === JSON.stringify(b)
}
