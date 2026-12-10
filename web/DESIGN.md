# Kaze dashboard: design direction

Kaze is a working tool for the engineers of one organisation. They open it to
find a server or a container, see what state it is in, and act on it.

Dial: ENERGY 1 / RHYTHM 2 / MOTION 1

- **Calm and dense.** Tables before cards, many rows per screen, no decoration.
- **Motion** only where it says something: a spinner while something loads.
  Nothing moves on a loop, and the terminal cursor does not blink.

## Identity

- **Name and mark.** "Kaze" is Japanese for wind. The mark is three lines of
  wind in the accent red (`src/components/logo.tsx`). It is a stand-in until
  there is a designed logo.
- **Typeface.** Noto Sans for headings and text alike. The system's fixed-width font for logs, IDs and commands,
  where every character must be the same width.
- **Shape.** Square corners everywhere, from the `sera` style and `--radius: 0`. Buttons, tabs
  and table headings are small capitals with wide spacing: that is the style
  the preset was chosen for, so it stays.
- **Icons.** Lucide (`lucide-react`), outline style, imported with the `Icon`
  suffix (`ServerIcon`), so they never clash with a component or type of the
  same name. A button that shows only an icon has a label for screen readers.

## Color

- Neutral greys carry everything.
- The current page in the sidebar is marked in red: a 3 px line, the icon
  and a faint red tint. The label keeps the normal text colour; light text on
  a solid red would fall under 4.5:1.
- **Red is the accent.** It fills the main action of a screen and draws the
  logo. Errors and removing things use the brighter `destructive` red, and a
  button that removes something is a pale red tint, never a solid fill, so it
  does not look like the main action.
- **Green means "online" and "running"**, and nothing else. It is a state
  colour (`--brand`), not the accent.
- Amber is for states that need a look but are not failures (paused, agent
  needs upgrade).
- The dark theme's `--primary` is too dark to draw on the background (2.4:1);
  it is for fills behind light text. Red drawn on the background, such as the
  logo, uses `--sidebar-primary`, which passes in both themes.
- A state is never told by color alone: it is always a word, and the mark in
  front of the word also differs in shape.
- Logs and the terminal are dark in both themes, because program output
  assumes a dark background.
- Both themes must pass WCAG AA. The pairings were measured; measure again
  when a token in `src/index.css` changes.

## Layout

- The areas of Kaze are in a sidebar on the left (the shadcn sidebar):
  servers, the audit log for those who may read it, and under
  "Administration" groups, users and roles for superadmins, and Settings for
  whoever may read or change them. The account menu is at its foot. It folds to a strip of
  icons (the button in the top row, or Ctrl+B / Cmd+B outside a text field),
  and the browser remembers that. On a phone it is a panel over the page.
- The sidebar takes its share of the window, so a table drops columns by
  the width of the page area (`@xl/page:`, `@3xl/page:`, `@4xl/page:`),
  never by the width of the window (`sm:`, `md:`, `lg:`).
- Controls are 44 px tall on a phone, so a finger hits them. This is set once
  in the button and select components, never per page.
- Every screen is built around the decision made on it. The servers list
  answers "which server, and is it reachable?", so the state comes right after
  the name.
- On a phone, tables keep the name, the state and the actions and drop the
  rest. Nothing scrolls sideways.

## Dates

- Every date is picked with the `DatePicker` or `DateRangePicker` of
  `src/components/date-picker.tsx`: a calendar in a popover, the same in every
  browser. Never a browser date input. A time of day beside a date is shadcn's
  time picker: an `Input type="time"` to the second, without the browser's
  clock button, with small "Date" and "Time" words over the two parts.

## Words

- Short sentences, plain words, no exclamation marks.
- Every empty, loading and error state says what is going on and what to do
  next. "No data" is not a message.
- Errors show the sentence the API wrote. Raw technical errors are never shown.

## Rules that are easy to break

- A control that goes somewhere is a link; one that does something is a button.
- No button without a working action, and no navigation entry for a page
  that does not exist yet.
- Numbers on screen are real, counted from what the API returned.
