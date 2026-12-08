import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty"

/** What a page shows to someone whose account may not use it. */
export function NotAllowed({ children }: { children: string }) {
  return (
    <Empty className="border">
      <EmptyHeader>
        <EmptyTitle>Not available to you</EmptyTitle>
        <EmptyDescription>{children}</EmptyDescription>
      </EmptyHeader>
    </Empty>
  )
}

/** The message of the pages that manage who may use Kaze. */
export const SUPERADMIN_ONLY =
  "Only superadmins manage users, roles and groups. Ask one of them if you need something changed."
