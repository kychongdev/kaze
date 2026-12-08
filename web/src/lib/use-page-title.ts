import { useEffect } from "react"

/** Sets the browser tab's title for the page that is shown. */
export function usePageTitle(title: string) {
  useEffect(() => {
    document.title = title ? `${title} · Kaze` : "Kaze"
  }, [title])
}
