import type { Group } from "@/api/client"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

import { EVERY_GROUP } from "@/lib/access"

/** The value that stands for "every group", since a select needs a string. */
export const ALL_GROUPS = EVERY_GROUP

/** Chooses where a role or permission applies: every group, or one. */
export function ScopeSelect({
  id,
  groups,
  value,
  onChange,
}: {
  id: string
  groups: Group[]
  value: string
  onChange: (value: string) => void
}) {
  const items = [
    { value: ALL_GROUPS, label: "All groups" },
    ...groups.map((group) => ({ value: group.id, label: group.name })),
  ]

  return (
    <Select
      items={items}
      value={value}
      onValueChange={(next) => onChange(next as string)}
    >
      <SelectTrigger id={id} className="w-full">
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        <SelectGroup>
          {items.map((item) => (
            <SelectItem key={item.value} value={item.value}>
              {item.label}
            </SelectItem>
          ))}
        </SelectGroup>
      </SelectContent>
    </Select>
  )
}
