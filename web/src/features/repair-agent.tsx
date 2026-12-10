import { useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { WrenchIcon } from "lucide-react"

import type { Server } from "@/api/client"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Dialog } from "@/components/ui/dialog"
import { SSHRunDialog } from "@/features/ssh-access"

/**
 * Puts the current agent on a server whose agent cannot be reached, over
 * SSH, and restarts it. Show it only to someone with server.install_ssh
 * for the server's group.
 */
export function RepairOverSSH({ server }: { server: Server }) {
  const queryClient = useQueryClient()
  const [isOpen, setIsOpen] = useState(false)

  return (
    <Dialog open={isOpen} onOpenChange={setIsOpen}>
      <Button
        variant="outline"
        size="sm"
        // Its own color: an alert's text is muted, and a muted button
        // reads as disabled.
        className="mt-2 text-foreground"
        onClick={() => setIsOpen(true)}
      >
        <WrenchIcon data-icon="inline-start" />
        Repair over SSH
      </Button>
      {/* Mounted only while open: the login is gone once it closes. */}
      {isOpen ? (
        <SSHRunDialog
          title={`Repair the agent of ${server.name}`}
          description={
            server.hostname
              ? `Kaze logs in over SSH, checks that the machine is ${server.hostname}, puts the current agent in place and restarts it. The server keeps its name, group and history.`
              : "Kaze logs in over SSH, puts the current agent in place and restarts it. The server keeps its name, group and history."
          }
          groupId={server.group_id}
          fieldsProblem={null}
          isRepair
          runPath={`/servers/${server.id}/ssh-repair`}
          runBody={(access) => access}
          runLabel="Repair agent"
          finished={() => (
            <Alert>
              <AlertTitle>{`${server.name} is connected again`}</AlertTitle>
              <AlertDescription>
                Its agent now runs the same version as Kaze.
              </AlertDescription>
            </Alert>
          )}
          onSucceeded={() =>
            void queryClient.invalidateQueries({
              queryKey: ["servers"],
            })
          }
          onClose={() => setIsOpen(false)}
        />
      ) : null}
    </Dialog>
  )
}
