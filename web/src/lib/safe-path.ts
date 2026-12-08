/**
 * Where to go after signing in. Only a path inside the dashboard is
 * accepted, so a crafted link cannot send someone to another site.
 */
export function safePath(redirectTo: string | undefined): string {
  const isLocalPath =
    redirectTo !== undefined &&
    redirectTo.startsWith("/") &&
    !redirectTo.startsWith("//") &&
    !redirectTo.startsWith("/\\") &&
    !redirectTo.startsWith("/login")

  return isLocalPath ? redirectTo : "/servers"
}
