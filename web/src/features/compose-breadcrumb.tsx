import { Link } from "@tanstack/react-router"

import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb"

/** Servers › server › Compose, and the project or page when there is one. */
export function ComposeBreadcrumb({
  serverId,
  serverName,
  page,
}: {
  serverId: string
  serverName?: string
  page?: string
}) {
  return (
    <Breadcrumb className="mb-4">
      <BreadcrumbList>
        <BreadcrumbItem>
          <BreadcrumbLink render={<Link to="/servers" />}>
            Servers
          </BreadcrumbLink>
        </BreadcrumbItem>
        <BreadcrumbSeparator />
        <BreadcrumbItem>
          <BreadcrumbLink
            render={<Link to="/servers/$serverId" params={{ serverId }} />}
          >
            {serverName ?? "Server"}
          </BreadcrumbLink>
        </BreadcrumbItem>
        <BreadcrumbSeparator />
        <BreadcrumbItem>
          {page === undefined ? (
            <BreadcrumbPage>Compose</BreadcrumbPage>
          ) : (
            <BreadcrumbLink
              render={
                <Link to="/servers/$serverId/compose" params={{ serverId }} />
              }
            >
              Compose
            </BreadcrumbLink>
          )}
        </BreadcrumbItem>
        {page !== undefined ? (
          <>
            <BreadcrumbSeparator />
            <BreadcrumbItem>
              <BreadcrumbPage>{page}</BreadcrumbPage>
            </BreadcrumbItem>
          </>
        ) : null}
      </BreadcrumbList>
    </Breadcrumb>
  )
}
