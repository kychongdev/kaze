import { useSyncExternalStore } from "react"

const MOBILE_QUERY = "(max-width: 767px)"

function subscribe(onChange: () => void) {
  const query = window.matchMedia(MOBILE_QUERY)

  query.addEventListener("change", onChange)

  return () => query.removeEventListener("change", onChange)
}

/**
 * Whether the window is as narrow as a phone. Read from the browser on the
 * first render already, so a phone never draws the desktop layout first.
 */
export function useIsMobile() {
  return useSyncExternalStore(
    subscribe,
    () => window.matchMedia(MOBILE_QUERY).matches
  )
}
