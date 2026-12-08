import { useState, type FormEvent } from "react"
import { useMutation, useQuery } from "@tanstack/react-query"
import { Link, useNavigate } from "@tanstack/react-router"
import { QRCodeSVG } from "qrcode.react"

import { api, isStatus, messageOf, unwrap } from "@/api/client"
import { AuthFrame } from "@/components/auth-frame"
import { CopyButton } from "@/components/copy-button"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  InputOTP,
  InputOTPGroup,
  InputOTPSlot,
} from "@/components/ui/input-otp"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import { dateTime } from "@/lib/format"
import { usePageTitle } from "@/lib/use-page-title"

const CODE_LENGTH = 6
const MIN_PASSWORD = 12
const MAX_PASSWORD = 128

/**
 * What a new user sees when they open their one-time setup link: they
 * choose a password and add Kaze to an authenticator app.
 */
export function SetupPage({ token }: { token: string }) {
  usePageTitle("Set up your account")

  const setup = useQuery({
    queryKey: ["setup", token],
    queryFn: () =>
      unwrap(api.GET("/auth/setup/{token}", { params: { path: { token } } })),
    // The link either works or it does not; asking again changes nothing.
    retry: false,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
  })

  if (setup.isPending) {
    return (
      <AuthFrame title="Set up your account">
        <div className="flex flex-col gap-4" role="status">
          <span className="sr-only">Checking your setup link</span>
          <Skeleton className="h-10 w-full" />
          <Skeleton className="h-10 w-full" />
          <Skeleton className="size-40" />
        </div>
      </AuthFrame>
    )
  }

  if (setup.isError) {
    const isBadLink = isStatus(setup.error, 404) || isStatus(setup.error, 400)

    return (
      <AuthFrame
        title={
          isBadLink ? "This link no longer works" : "Could not open the link"
        }
      >
        <Alert variant="destructive">
          <AlertTitle>
            {isBadLink ? "Used or expired" : "Something went wrong"}
          </AlertTitle>
          <AlertDescription>
            {isBadLink
              ? "A setup link works once and for a limited time. Ask the person who sent it for a new one."
              : messageOf(setup.error)}
          </AlertDescription>
        </Alert>
        <p className="mt-6 text-sm text-muted-foreground">
          Already finished setup?{" "}
          <Link
            to="/login"
            search={{}}
            className="text-foreground underline underline-offset-4"
          >
            Sign in
          </Link>
        </p>
      </AuthFrame>
    )
  }

  return <SetupForm token={token} info={setup.data} />
}

function SetupForm({
  token,
  info,
}: {
  token: string
  info: {
    email: string
    name: string
    totp_secret: string
    totp_url: string
    expires_at: string
  }
}) {
  const [password, setPassword] = useState("")
  const [repeat, setRepeat] = useState("")
  const [code, setCode] = useState("")
  const [wasSubmitted, setWasSubmitted] = useState(false)
  const navigate = useNavigate()

  const passwordError =
    password.length < MIN_PASSWORD
      ? `Use at least ${MIN_PASSWORD} characters.`
      : password.length > MAX_PASSWORD
        ? `Use at most ${MAX_PASSWORD} characters.`
        : ""
  const repeatError =
    repeat !== password ? "The two passwords are not the same." : ""
  const codeError = code.length < CODE_LENGTH ? "Type all 6 digits." : ""
  const hasErrors = Boolean(passwordError || repeatError || codeError)

  const finish = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/auth/setup/{token}", {
          params: { path: { token } },
          body: { password, totp_code: code },
        })
      ),
    onSuccess: () => navigate({ to: "/login", search: { ready: true } }),
    onError: () => setCode(""),
  })

  function submit(event: FormEvent) {
    event.preventDefault()
    setWasSubmitted(true)

    if (!hasErrors) {
      finish.mutate()
    }
  }

  const showError = (message: string) =>
    wasSubmitted && message ? message : ""

  return (
    <AuthFrame
      title="Set up your account"
      description={
        <>
          For {info.name} ({info.email}). This link works until{" "}
          {dateTime(info.expires_at)}.
        </>
      }
    >
      <form onSubmit={submit} noValidate>
        <FieldGroup className="gap-8">
          {finish.isError ? (
            <Alert variant="destructive">
              <AlertTitle>Setup was not finished</AlertTitle>
              <AlertDescription>{messageOf(finish.error)}</AlertDescription>
            </Alert>
          ) : null}

          <FieldSet className="gap-5">
            <FieldLegend className="font-heading text-base font-semibold normal-case">
              Choose a password
            </FieldLegend>
            <Field
              data-invalid={Boolean(showError(passwordError)) || undefined}
            >
              <FieldLabel htmlFor="new-password">Password</FieldLabel>
              <Input
                id="new-password"
                type="password"
                autoComplete="new-password"
                autoFocus
                aria-invalid={Boolean(showError(passwordError)) || undefined}
                aria-describedby="new-password-hint"
                value={password}
                onChange={(event) => setPassword(event.target.value)}
              />
              <FieldDescription id="new-password-hint">
                At least {MIN_PASSWORD} characters. A sentence you can remember
                works well.
              </FieldDescription>
              <FieldError>{showError(passwordError)}</FieldError>
            </Field>
            <Field data-invalid={Boolean(showError(repeatError)) || undefined}>
              <FieldLabel htmlFor="repeat-password">Password again</FieldLabel>
              <Input
                id="repeat-password"
                type="password"
                autoComplete="new-password"
                aria-invalid={Boolean(showError(repeatError)) || undefined}
                value={repeat}
                onChange={(event) => setRepeat(event.target.value)}
              />
              <FieldError>{showError(repeatError)}</FieldError>
            </Field>
          </FieldSet>

          <FieldSet className="gap-5">
            <FieldLegend className="font-heading text-base font-semibold normal-case">
              Add Kaze to your authenticator app
            </FieldLegend>
            <p className="text-sm text-muted-foreground">
              Kaze asks for a code from an authenticator app at every sign-in.
              Scan this with an app such as Google Authenticator, 1Password or
              Aegis.
            </p>
            {/* A QR code is read by a camera, so it is black on white in both themes. */}
            <div className="w-fit bg-white p-3">
              <QRCodeSVG
                value={info.totp_url}
                size={168}
                title="QR code to add Kaze to an authenticator app"
              />
            </div>
            <div className="flex flex-col gap-2">
              <p className="text-sm text-muted-foreground">
                Cannot scan it? Type this key into the app instead.
              </p>
              <div className="flex flex-wrap items-center gap-3">
                <code className="font-mono text-sm break-all">
                  {info.totp_secret}
                </code>
                <CopyButton
                  text={info.totp_secret}
                  label="Copy the setup key"
                />
              </div>
            </div>
            <Field data-invalid={Boolean(showError(codeError)) || undefined}>
              <FieldLabel htmlFor="setup-code">Code from the app</FieldLabel>
              <InputOTP
                id="setup-code"
                maxLength={CODE_LENGTH}
                value={code}
                onChange={setCode}
                aria-invalid={Boolean(showError(codeError)) || undefined}
              >
                <InputOTPGroup>
                  {Array.from({ length: CODE_LENGTH }, (_, index) => (
                    <InputOTPSlot key={index} index={index} />
                  ))}
                </InputOTPGroup>
              </InputOTP>
              <FieldDescription>
                This proves the app was set up correctly.
              </FieldDescription>
              <FieldError>{showError(codeError)}</FieldError>
            </Field>
          </FieldSet>

          <Button type="submit" disabled={finish.isPending}>
            {finish.isPending ? <Spinner data-icon="inline-start" /> : null}
            Finish setup
          </Button>
        </FieldGroup>
      </form>
    </AuthFrame>
  )
}
