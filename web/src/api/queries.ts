import { queryOptions } from "@tanstack/react-query"

import { api, unwrap } from "./client"

/** How often lists that change by themselves are fetched again. */
const REFRESH_MS = 5000

export const meQuery = queryOptions({
  queryKey: ["me"],
  queryFn: () => unwrap(api.GET("/auth/me")),
  staleTime: 60_000,
})

export const groupsQuery = queryOptions({
  queryKey: ["groups"],
  queryFn: () => unwrap(api.GET("/groups")),
  // Groups rarely change, but a new one must show up without a reload.
  refetchInterval: 6 * REFRESH_MS,
})

export const usersQuery = queryOptions({
  queryKey: ["users"],
  queryFn: () => unwrap(api.GET("/users")),
})

export function userQuery(userId: string) {
  return queryOptions({
    queryKey: ["users", userId],
    queryFn: () =>
      unwrap(api.GET("/users/{id}", { params: { path: { id: userId } } })),
  })
}

export function userAccessQuery(userId: string) {
  return queryOptions({
    queryKey: ["users", userId, "access"],
    queryFn: () =>
      unwrap(
        api.GET("/users/{id}/access", { params: { path: { id: userId } } })
      ),
  })
}

export const rolesQuery = queryOptions({
  queryKey: ["roles"],
  queryFn: () => unwrap(api.GET("/roles")),
})

/** The fixed list of things a user can be allowed to do. It never changes while Kaze runs. */
export const permissionsQuery = queryOptions({
  queryKey: ["permissions"],
  queryFn: () => unwrap(api.GET("/permissions")),
  staleTime: Infinity,
})

/** Every action the audit log can record. It never changes while Kaze runs. */
export const auditActionsQuery = queryOptions({
  queryKey: ["audit", "actions"],
  queryFn: () => unwrap(api.GET("/audit/actions")),
  staleTime: Infinity,
})

export const previewsQuery = queryOptions({
  queryKey: ["previews"],
  queryFn: () => unwrap(api.GET("/previews")),
  refetchInterval: 6 * REFRESH_MS,
})

export const alertChannelsQuery = queryOptions({
  queryKey: ["alerts", "channels"],
  queryFn: () => unwrap(api.GET("/alert-channels")),
})

export const alertRulesQuery = queryOptions({
  queryKey: ["alerts", "rules"],
  queryFn: () => unwrap(api.GET("/alert-rules")),
})

/** The containers and Compose projects of a server that container rules leave alone. */
export function alertExclusionsQuery(serverId: string) {
  return queryOptions({
    queryKey: ["alerts", "exclusions", serverId],
    queryFn: () =>
      unwrap(
        api.GET("/servers/{id}/alert-exclusions", {
          params: { path: { id: serverId } },
        })
      ),
  })
}

/** Every check the user may see, with how it did lately. */
export const uptimeChecksQuery = queryOptions({
  queryKey: ["uptime", "checks"],
  queryFn: () => unwrap(api.GET("/uptime-checks")),
  refetchInterval: 3 * REFRESH_MS,
})

export const cleanupPlansQuery = queryOptions({
  queryKey: ["cleanup", "plans"],
  queryFn: () => unwrap(api.GET("/cleanup-plans")),
  // Often enough that a form open for a while learns of another's change.
  refetchInterval: 5_000,
})

export const backupPlansQuery = queryOptions({
  queryKey: ["backups", "plans"],
  queryFn: () => unwrap(api.GET("/backup-plans")),
  // Often enough that a form open for a while learns of another's change,
  // and a plan's last run shows soon after it ends.
  refetchInterval: 15_000,
})

export const backupDestinationsQuery = queryOptions({
  queryKey: ["backups", "destinations"],
  queryFn: () => unwrap(api.GET("/backup-destinations")),
})

export function volumesQuery(serverId: string) {
  return queryOptions({
    queryKey: ["servers", serverId, "volumes"],
    queryFn: () =>
      unwrap(
        api.GET("/servers/{id}/docker/volumes", {
          params: { path: { id: serverId } },
        })
      ),
  })
}

export const serversQuery = queryOptions({
  queryKey: ["servers"],
  queryFn: () => unwrap(api.GET("/servers")),
  refetchInterval: REFRESH_MS,
})

/** The newest sample of every server with metrics the user may see. */
export const metricsOverviewQuery = queryOptions({
  queryKey: ["metrics", "overview"],
  queryFn: () => unwrap(api.GET("/metrics/overview")),
  refetchInterval: REFRESH_MS,
})

export function serverQuery(serverId: string) {
  return queryOptions({
    queryKey: ["servers", serverId],
    queryFn: () =>
      unwrap(api.GET("/servers/{id}", { params: { path: { id: serverId } } })),
    refetchInterval: REFRESH_MS,
  })
}

/**
 * The caller's open terminals on a server that its agent keeps running,
 * or, with isEveryone, everyone's (superadmins only).
 */
export function terminalsQuery(serverId: string, isEveryone = false) {
  return queryOptions({
    queryKey: [
      "servers",
      serverId,
      "terminals",
      isEveryone ? "everyone" : "own",
    ],
    queryFn: () =>
      unwrap(
        api.GET("/servers/{id}/terminals", {
          params: { path: { id: serverId }, query: { everyone: isEveryone } },
        })
      ),
  })
}

export function containersQuery(serverId: string) {
  return queryOptions({
    queryKey: ["servers", serverId, "containers"],
    queryFn: () =>
      unwrap(
        api.GET("/servers/{id}/docker/containers", {
          params: { path: { id: serverId }, query: { all: true } },
        })
      ),
    refetchInterval: REFRESH_MS,
  })
}

export function containerQuery(serverId: string, containerId: string) {
  return queryOptions({
    queryKey: ["servers", serverId, "containers", containerId],
    queryFn: () =>
      unwrap(
        api.GET("/servers/{id}/docker/containers/{cid}", {
          params: { path: { id: serverId, cid: containerId } },
        })
      ) as Promise<ContainerDetails>,
    refetchInterval: REFRESH_MS,
  })
}

export function imagesQuery(serverId: string) {
  return queryOptions({
    queryKey: ["servers", serverId, "images"],
    queryFn: () =>
      unwrap(
        api.GET("/servers/{id}/docker/images", {
          params: { path: { id: serverId } },
        })
      ),
    refetchInterval: 2 * REFRESH_MS,
  })
}

export function composeProjectsQuery(serverId: string) {
  return queryOptions({
    queryKey: ["servers", serverId, "compose"],
    queryFn: () =>
      unwrap(
        api.GET("/servers/{id}/compose", { params: { path: { id: serverId } } })
      ),
    refetchInterval: REFRESH_MS,
  })
}

export function composeProjectQuery(serverId: string, name: string) {
  return queryOptions({
    queryKey: ["servers", serverId, "compose", name],
    queryFn: () =>
      unwrap(
        api.GET("/servers/{id}/compose/{name}", {
          params: { path: { id: serverId, name } },
        })
      ),
    refetchInterval: REFRESH_MS,
  })
}

export function composeVersionsQuery(serverId: string, name: string) {
  return queryOptions({
    queryKey: ["servers", serverId, "compose", name, "versions"],
    queryFn: () =>
      unwrap(
        api.GET("/servers/{id}/compose/{name}/versions", {
          params: { path: { id: serverId, name } },
        })
      ),
    // Someone else may deploy while this page is open.
    refetchInterval: 2 * REFRESH_MS,
  })
}

/** The files of one version; version 0 is the current one. */
export function composeFilesQuery(
  serverId: string,
  name: string,
  version: number
) {
  return queryOptions({
    queryKey: ["servers", serverId, "compose", name, "versions", version],
    queryFn: () =>
      unwrap(
        api.GET("/servers/{id}/compose/{name}/versions/{version}", {
          params: { path: { id: serverId, name, version } },
        })
      ),
    // A stored version never changes; the current one changes with a deploy,
    // which refetches it.
    staleTime: version === 0 ? 2000 : Infinity,
  })
}

/**
 * The parts of Docker's own container description the dashboard reads. The
 * API passes Docker's JSON through, so every field may be missing.
 */
export type ContainerDetails = {
  Id?: string
  Name?: string
  Created?: string
  Path?: string
  Args?: string[]
  State?: {
    Status?: string
    Running?: boolean
    ExitCode?: number
    StartedAt?: string
    FinishedAt?: string
    Error?: string
  }
  Config?: {
    Image?: string
    /** Keyed like "80/tcp". */
    ExposedPorts?: Record<string, unknown> | null
    Env?: string[]
    Cmd?: string[] | null
    Entrypoint?: string[] | null
    Labels?: Record<string, string>
  }
  HostConfig?: {
    RestartPolicy?: { Name?: string; MaximumRetryCount?: number }
    /** The published ports as asked for, keyed like "80/tcp". */
    PortBindings?: Record<
      string,
      { HostIp?: string; HostPort?: string }[] | null
    > | null
    /** Removed by Docker when it stops (docker run --rm). */
    AutoRemove?: boolean
  }
  Mounts?: {
    Type?: string
    Name?: string
    Source?: string
    Destination?: string
    RW?: boolean
  }[]
  NetworkSettings?: {
    Ports?: Record<string, { HostIp?: string; HostPort?: string }[] | null>
    Networks?: Record<string, { IPAddress?: string }>
  }
}

export function composeHooksQuery(serverId: string, name: string) {
  return queryOptions({
    queryKey: ["servers", serverId, "compose", name, "hooks"],
    queryFn: () =>
      unwrap(
        api.GET("/servers/{id}/compose/{name}/hooks", {
          params: { path: { id: serverId, name } },
        })
      ),
  })
}

/** The newest runs of a project, from the dashboard and from hooks. */
export function composeRunsQuery(serverId: string, name: string) {
  return queryOptions({
    queryKey: ["servers", serverId, "compose", name, "runs"],
    queryFn: () =>
      unwrap(
        api.GET("/servers/{id}/compose/{name}/runs", {
          params: { path: { id: serverId, name } },
        })
      ),
    // A hook can start a run at any time; one that runs is followed closely.
    refetchInterval: (query) =>
      query.state.data?.some((run) => !run.ended_at)
        ? REFRESH_MS
        : 2 * REFRESH_MS,
  })
}

/** One run with its output. */
export function composeRunQuery(serverId: string, name: string, runId: string) {
  return queryOptions({
    queryKey: ["servers", serverId, "compose", name, "runs", runId],
    queryFn: () =>
      unwrap(
        api.GET("/servers/{id}/compose/{name}/runs/{runId}", {
          params: { path: { id: serverId, name, runId } },
        })
      ),
    // A run that has ended never changes again.
    refetchInterval: (query) =>
      query.state.data && !query.state.data.run.ended_at ? 2000 : false,
  })
}
