import {
  createContext,
  useCallback,
  useContext,
  useEffectEvent,
  useMemo,
  useState,
  type ReactNode,
} from "react"

import { useMountEffect } from "@/lib/use-mount-effect"

type Theme = "dark" | "light" | "system"
type ResolvedTheme = "dark" | "light"

type ThemeProviderProps = {
  children: ReactNode
  defaultTheme?: Theme
  storageKey?: string
  disableTransitionOnChange?: boolean
}

type ThemeProviderState = {
  theme: Theme
  setTheme: (theme: Theme) => void
}

const COLOR_SCHEME_QUERY = "(prefers-color-scheme: dark)"
const THEME_VALUES: Theme[] = ["dark", "light", "system"]

const ThemeProviderContext = createContext<ThemeProviderState | undefined>(
  undefined
)

function isTheme(value: string | null): value is Theme {
  if (value === null) {
    return false
  }

  return THEME_VALUES.includes(value as Theme)
}

function getSystemTheme(): ResolvedTheme {
  if (window.matchMedia(COLOR_SCHEME_QUERY).matches) {
    return "dark"
  }

  return "light"
}

function disableTransitionsTemporarily() {
  const style = document.createElement("style")
  style.appendChild(
    document.createTextNode(
      "*,*::before,*::after{-webkit-transition:none!important;transition:none!important}"
    )
  )
  document.head.appendChild(style)

  return () => {
    window.getComputedStyle(document.body)
    requestAnimationFrame(() => {
      requestAnimationFrame(() => {
        style.remove()
      })
    })
  }
}

function isEditableTarget(target: EventTarget | null) {
  if (!(target instanceof HTMLElement)) {
    return false
  }

  if (target.isContentEditable) {
    return true
  }

  const editableParent = target.closest(
    "input, textarea, select, [contenteditable='true']"
  )
  if (editableParent) {
    return true
  }

  return false
}

export function ThemeProvider({
  children,
  defaultTheme = "system",
  storageKey = "theme",
  disableTransitionOnChange = true,
  ...props
}: ThemeProviderProps) {
  const [theme, setThemeState] = useState<Theme>(() => {
    const storedTheme = localStorage.getItem(storageKey)
    if (isTheme(storedTheme)) {
      return storedTheme
    }

    return defaultTheme
  })

  // Puts the theme on the page, as a class on <html>.
  const applyTheme = useCallback(
    (nextTheme: Theme) => {
      const root = document.documentElement
      const resolvedTheme =
        nextTheme === "system" ? getSystemTheme() : nextTheme
      const restoreTransitions = disableTransitionOnChange
        ? disableTransitionsTemporarily()
        : null

      root.classList.remove("light", "dark")
      root.classList.add(resolvedTheme)

      if (restoreTransitions) {
        restoreTransitions()
      }
    },
    [disableTransitionOnChange]
  )

  // The one way the theme changes: remembered, kept in state and shown.
  const setTheme = useCallback(
    (nextTheme: Theme) => {
      localStorage.setItem(storageKey, nextTheme)
      setThemeState(nextTheme)
      applyTheme(nextTheme)
    },
    [storageKey, applyTheme]
  )

  // The listeners below are set up once and read the current theme here.
  const onSystemChange = useEffectEvent(() => {
    if (theme === "system") {
      applyTheme("system")
    }
  })

  const onKeyDown = useEffectEvent((event: KeyboardEvent) => {
    if (event.repeat) {
      return
    }

    if (event.metaKey || event.ctrlKey || event.altKey) {
      return
    }

    if (isEditableTarget(event.target)) {
      return
    }

    if (event.key.toLowerCase() !== "d") {
      return
    }

    const shown = theme === "system" ? getSystemTheme() : theme
    setTheme(shown === "dark" ? "light" : "dark")
  })

  // Another tab changed the theme. It already stored it.
  const onStorage = useEffectEvent((event: StorageEvent) => {
    if (event.storageArea !== localStorage || event.key !== storageKey) {
      return
    }

    const nextTheme = isTheme(event.newValue) ? event.newValue : defaultTheme
    setThemeState(nextTheme)
    applyTheme(nextTheme)
  })

  useMountEffect(() => {
    applyTheme(theme)

    const mediaQuery = window.matchMedia(COLOR_SCHEME_QUERY)
    const handleSystemChange = () => onSystemChange()
    const handleKeyDown = (event: KeyboardEvent) => onKeyDown(event)
    const handleStorage = (event: StorageEvent) => onStorage(event)

    mediaQuery.addEventListener("change", handleSystemChange)
    window.addEventListener("keydown", handleKeyDown)
    window.addEventListener("storage", handleStorage)

    return () => {
      mediaQuery.removeEventListener("change", handleSystemChange)
      window.removeEventListener("keydown", handleKeyDown)
      window.removeEventListener("storage", handleStorage)
    }
  })

  const value = useMemo(
    () => ({
      theme,
      setTheme,
    }),
    [theme, setTheme]
  )

  return (
    <ThemeProviderContext.Provider {...props} value={value}>
      {children}
    </ThemeProviderContext.Provider>
  )
}

export const useTheme = () => {
  const context = useContext(ThemeProviderContext)

  if (context === undefined) {
    throw new Error("useTheme must be used within a ThemeProvider")
  }

  return context
}
