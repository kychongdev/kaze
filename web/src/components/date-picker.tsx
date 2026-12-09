import { useState } from "react"
import { CalendarIcon, XIcon } from "lucide-react"

import { Button } from "@/components/ui/button"
import { Calendar } from "@/components/ui/calendar"
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@/components/ui/popover"
import { dateOfDay, dayOfDate, dayText } from "@/lib/dates"
import { cn } from "@/lib/utils"

/** A date button looks like the fields beside it: a line under the text. */
const FIELD_TRIGGER =
  "flex h-10 items-center gap-2 border border-transparent border-b-input bg-transparent px-0 text-left text-sm whitespace-nowrap transition-[color,border-color] outline-none focus-visible:border-b-ring max-sm:h-11 [&_svg]:size-3.5 [&_svg]:shrink-0 [&_svg]:text-muted-foreground"

/**
 * Picks one local day ("2026-12-08") in a calendar. Every date input in the
 * dashboard is one of these, so dates look the same in every browser.
 */
export function DatePicker({
  id,
  value,
  onChange,
  placeholder = "Pick a day",
  className,
}: {
  id?: string
  value: string | undefined
  onChange: (day: string | undefined) => void
  placeholder?: string
  className?: string
}) {
  const [isOpen, setIsOpen] = useState(false)
  const selected = value ? dateOfDay(value) : undefined

  return (
    <Popover open={isOpen} onOpenChange={setIsOpen}>
      <PopoverTrigger
        render={
          <button
            type="button"
            id={id}
            className={cn(
              FIELD_TRIGGER,
              !selected && "text-muted-foreground",
              className
            )}
          />
        }
      >
        <CalendarIcon aria-hidden="true" />
        {selected && value ? dayText(value) : placeholder}
      </PopoverTrigger>
      <PopoverContent className="w-auto p-0" align="start">
        <Calendar
          mode="single"
          selected={selected}
          defaultMonth={selected}
          onSelect={(date) => {
            onChange(date ? dayOfDate(date) : undefined)
            setIsOpen(false)
          }}
        />
      </PopoverContent>
    </Popover>
  )
}

/** A start and an end day, both local days and both optional. */
export type DayRange = { from?: string; to?: string }

/**
 * Picks a range of local days in one calendar: the first click is the
 * start, the second the end. Either end may be left open.
 */
export function DateRangePicker({
  id,
  value,
  onChange,
  placeholder = "Any day",
  className,
}: {
  id?: string
  value: DayRange
  onChange: (range: DayRange) => void
  placeholder?: string
  className?: string
}) {
  const from = value.from ? dateOfDay(value.from) : undefined
  const to = value.to ? dateOfDay(value.to) : undefined
  const isEmpty = !from && !to

  return (
    <div className={cn("flex items-center gap-1", className)}>
      <Popover>
        <PopoverTrigger
          render={
            <button
              type="button"
              id={id}
              className={cn(
                FIELD_TRIGGER,
                "min-w-0 flex-1",
                isEmpty && "text-muted-foreground"
              )}
            />
          }
        >
          <CalendarIcon aria-hidden="true" />
          <span className="truncate">{rangeText(value) || placeholder}</span>
        </PopoverTrigger>
        <PopoverContent className="w-auto p-0" align="start">
          <Calendar
            mode="range"
            selected={{ from, to }}
            defaultMonth={from ?? to}
            onSelect={(range) =>
              onChange({
                from: range?.from ? dayOfDate(range.from) : undefined,
                to: range?.to ? dayOfDate(range.to) : undefined,
              })
            }
          />
        </PopoverContent>
      </Popover>
      {isEmpty ? null : (
        <Button
          variant="ghost"
          size="icon"
          aria-label="Clear the dates"
          onClick={() => onChange({})}
        >
          <XIcon />
        </Button>
      )}
    </div>
  )
}

/** "8 Dec 2026 – 10 Dec 2026", "From 8 Dec 2026", "Until 10 Dec 2026". */
export function rangeText(range: DayRange): string {
  const from = range.from ? dayText(range.from) : ""
  const to = range.to ? dayText(range.to) : ""

  if (from && to) {
    return from === to ? from : `${from} – ${to}`
  }

  if (from) {
    return `From ${from}`
  }

  return to ? `Until ${to}` : ""
}
