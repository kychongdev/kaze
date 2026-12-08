import type { ReactNode } from "react"

import { Logo } from "@/components/logo"

/** The frame of the pages people see before they are signed in. */
export function AuthFrame({
  title,
  description,
  children,
}: {
  title: string
  description?: ReactNode
  children: ReactNode
}) {
  return (
    <main className="flex min-h-svh items-start justify-center px-4 py-10 sm:items-center">
      <div className="w-full max-w-sm">
        <div className="mb-8 flex items-center gap-2 font-heading text-lg font-semibold">
          <Logo className="size-6" />
          Kaze
        </div>
        <h1 className="font-heading text-2xl font-semibold">{title}</h1>
        {description ? (
          <p className="mt-2 text-sm text-muted-foreground">{description}</p>
        ) : null}
        <div className="mt-6">{children}</div>
      </div>
    </main>
  )
}
