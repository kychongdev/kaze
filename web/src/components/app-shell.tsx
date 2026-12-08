import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query"
import { Link, Outlet, useNavigate } from "@tanstack/react-router"
import { RiArrowDownSLine } from "@remixicon/react"

import { api, unwrap } from "@/api/client"
import { meQuery } from "@/api/queries"
import { Logo } from "@/components/logo"
import { useTheme } from "@/components/theme-provider"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"

/**
 * The frame around every signed-in page. Kaze has one area so far, the
 * servers, so the frame is a single bar: a sidebar with one entry would
 * only take width away from the tables.
 */
export function AppShell() {
  return (
    <div className="flex min-h-svh flex-col">
      <a
        href="#content"
        className="sr-only focus:not-sr-only focus:absolute focus:top-2 focus:left-2 focus:z-50 focus:bg-background focus:px-3 focus:py-2 focus:text-sm focus:ring-2 focus:ring-ring"
      >
        Skip to content
      </a>

      <header className="border-b bg-background">
        <div className="mx-auto flex h-14 w-full max-w-7xl items-center gap-4 px-4 sm:gap-8 sm:px-6">
          <Link
            to="/servers"
            className="flex items-center gap-2 font-heading text-base font-semibold"
          >
            <Logo />
            Kaze
          </Link>

          <nav aria-label="Main" className="flex h-full items-stretch">
            <Link
              to="/servers"
              className="flex items-center border-b-2 px-1 text-sm"
              // The current area is marked by a line and by weight, not by
              // color alone.
              activeProps={{
                className: "border-foreground font-medium text-foreground",
                "aria-current": "page",
              }}
              inactiveProps={{
                className:
                  "border-transparent text-muted-foreground hover:text-foreground",
              }}
            >
              Servers
            </Link>
          </nav>

          <div className="ml-auto">
            <AccountMenu />
          </div>
        </div>
      </header>

      <main
        id="content"
        className="mx-auto w-full max-w-7xl flex-1 px-4 py-6 sm:px-6 sm:py-8"
      >
        <Outlet />
      </main>
    </div>
  )
}

function AccountMenu() {
  const { data: me } = useSuspenseQuery(meQuery)
  const { theme, setTheme } = useTheme()
  const queryClient = useQueryClient()
  const navigate = useNavigate()

  const signOut = useMutation({
    mutationFn: () => unwrap(api.POST("/auth/logout")),
    // Whatever the server said, this browser forgets what it knew.
    onSettled: async () => {
      queryClient.clear()
      await navigate({ to: "/login" })
    },
  })

  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        render={
          <Button
            variant="ghost"
            size="sm"
            className="max-w-48 tracking-normal normal-case"
          />
        }
      >
        <span className="truncate">{me.user.name}</span>
        <RiArrowDownSLine data-icon="inline-end" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-56">
        <DropdownMenuGroup>
          <DropdownMenuLabel className="truncate font-normal tracking-normal normal-case">
            {me.user.email}
          </DropdownMenuLabel>
        </DropdownMenuGroup>
        <DropdownMenuSeparator />
        <DropdownMenuGroup>
          <DropdownMenuLabel>Theme</DropdownMenuLabel>
          <DropdownMenuRadioGroup
            value={theme}
            onValueChange={(value) => setTheme(value as typeof theme)}
          >
            <DropdownMenuRadioItem value="light">Light</DropdownMenuRadioItem>
            <DropdownMenuRadioItem value="dark">Dark</DropdownMenuRadioItem>
            <DropdownMenuRadioItem value="system">
              Same as system
            </DropdownMenuRadioItem>
          </DropdownMenuRadioGroup>
        </DropdownMenuGroup>
        <DropdownMenuSeparator />
        <DropdownMenuGroup>
          <DropdownMenuItem
            disabled={signOut.isPending}
            onClick={() => signOut.mutate()}
          >
            Sign out
          </DropdownMenuItem>
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
