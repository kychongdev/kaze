import type { Server } from "@/api/client"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { timeAgo } from "@/lib/format"

/** Why the containers cannot be shown, and what to do about it. */
export function ServerUnreachable({ server }: { server: Server }) {
  if (server.status === "agent_outdated") {
    return (
      <Alert>
        <AlertTitle>The agent on this server is too old</AlertTitle>
        <AlertDescription>
          It tried to connect, but it does not speak this version of Kaze.
          Replace the kaze binary on the server with the current one, then run{" "}
          <code className="font-mono whitespace-nowrap text-foreground">
            systemctl restart kaze-agent
          </code>
          .
        </AlertDescription>
      </Alert>
    )
  }

  return (
    <Alert>
      <AlertTitle>This server is offline</AlertTitle>
      <AlertDescription>
        {server.last_seen_at
          ? `Its agent was last connected ${timeAgo(server.last_seen_at)}. `
          : "Its agent has never connected. "}
        Kaze cannot reach its Docker until the agent is back. On the server,{" "}
        <code className="font-mono whitespace-nowrap text-foreground">
          systemctl status kaze-agent
        </code>{" "}
        shows what it is doing. This page updates by itself when the server
        returns.
      </AlertDescription>
    </Alert>
  )
}
