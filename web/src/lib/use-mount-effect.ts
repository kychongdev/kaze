import { useEffect } from "react"

/**
 * Runs once when a component mounts, and its cleanup when it unmounts. For
 * setting up something outside React: a subscription, a stream, a timer.
 *
 * Components do not call useEffect themselves (see the no-use-effect
 * skill): what looks like an effect is nearly always derived state, an
 * event handler, a key or a query.
 */
export function useMountEffect(effect: () => void | (() => void)) {
  // eslint-disable-next-line react-hooks/exhaustive-deps -- on mount only, by design
  useEffect(effect, [])
}
