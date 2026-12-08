import { cn } from "@/lib/utils"

/**
 * The Kaze mark: three lines of wind ("kaze" is Japanese for wind). Drawn
 * here, in the accent red, as a stand-in until Kaze has a designed logo.
 */
export function Logo({ className }: { className?: string }) {
  return (
    <svg
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      className={cn("size-5 text-sidebar-primary", className)}
    >
      <path d="M3 8h8.5a2.5 2.5 0 1 0-2.5-2.5" />
      <path d="M3 12h14.5a3 3 0 1 1-3 3" />
      <path d="M3 16h6.5a2.5 2.5 0 1 1-2.5 2.5" />
    </svg>
  )
}
