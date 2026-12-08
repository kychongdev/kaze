import type { SetupLink } from "@/api/client"
import { CopyButton } from "@/components/copy-button"
import { Button } from "@/components/ui/button"
import {
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { dateTime } from "@/lib/format"

/**
 * Shows a one-time setup link. Whoever opens it first sets the account's
 * password, so the text says how to hand it over.
 */
export function SetupLinkResult({
  title,
  email,
  link,
  onDone,
}: {
  title: string
  email: string
  link: SetupLink
  onDone: () => void
}) {
  return (
    <DialogContent className="sm:max-w-xl">
      <DialogHeader className="pr-10">
        <DialogTitle>{title}</DialogTitle>
        <DialogDescription>
          Send this link to {email} over a private channel. Whoever opens it
          first chooses the password, so do not post it where others can read
          it. It works once, until {dateTime(link.expires_at)}, and is not shown
          again after you close this.
        </DialogDescription>
      </DialogHeader>

      <div className="flex flex-col gap-2">
        <div className="flex items-center justify-between gap-3">
          <span className="text-sm font-medium">Setup link</span>
          <CopyButton text={link.url} label="Copy the setup link" />
        </div>
        <code className="block bg-muted px-3 py-2 font-mono text-xs wrap-anywhere">
          {link.url}
        </code>
      </div>

      <DialogFooter>
        <Button type="button" onClick={onDone}>
          Done
        </Button>
      </DialogFooter>
    </DialogContent>
  )
}
