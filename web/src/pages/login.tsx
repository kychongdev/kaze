import { useState, type FormEvent } from "react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useRouter } from "@tanstack/react-router"

import { api, messageOf, unwrap } from "@/api/client"
import { meQuery } from "@/api/queries"
import { AuthFrame } from "@/components/auth-frame"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  InputOTP,
  InputOTPGroup,
  InputOTPSlot,
} from "@/components/ui/input-otp"
import { Spinner } from "@/components/ui/spinner"
import { safePath } from "@/lib/safe-path"
import { usePageTitle } from "@/lib/use-page-title"

const CODE_LENGTH = 6

/**
 * Signing in takes two steps, because the API does: the password first,
 * then the code from the authenticator app.
 */
export function LoginPage({
  redirectTo,
  isNewAccount,
}: {
  redirectTo?: string
  isNewAccount: boolean
}) {
  const [step, setStep] = useState<"password" | "code">("password")

  usePageTitle("Sign in")

  if (step === "code") {
    return (
      <CodeStep redirectTo={redirectTo} onBack={() => setStep("password")} />
    )
  }

  return (
    <PasswordStep
      isNewAccount={isNewAccount}
      onAccepted={() => setStep("code")}
    />
  )
}

function PasswordStep({
  isNewAccount,
  onAccepted,
}: {
  isNewAccount: boolean
  onAccepted: () => void
}) {
  const [email, setEmail] = useState("")
  const [password, setPassword] = useState("")
  const [wasSubmitted, setWasSubmitted] = useState(false)

  const emailError =
    wasSubmitted && !email.trim() ? "Type your email address." : ""
  const passwordError = wasSubmitted && !password ? "Type your password." : ""

  const login = useMutation({
    mutationFn: () =>
      unwrap(api.POST("/auth/login", { body: { email, password } })),
    onSuccess: onAccepted,
  })

  function submit(event: FormEvent) {
    event.preventDefault()
    setWasSubmitted(true)

    if (email.trim() && password) {
      login.mutate()
    }
  }

  return (
    <AuthFrame title="Sign in">
      <form onSubmit={submit} noValidate>
        <FieldGroup className="gap-6">
          {isNewAccount && !login.isError ? (
            <Alert>
              <AlertTitle>Your account is ready</AlertTitle>
              <AlertDescription>
                Sign in with the password you just chose.
              </AlertDescription>
            </Alert>
          ) : null}

          {login.isError ? (
            <Alert variant="destructive">
              <AlertTitle>Could not sign in</AlertTitle>
              <AlertDescription>{messageOf(login.error)}</AlertDescription>
            </Alert>
          ) : null}

          <Field data-invalid={Boolean(emailError) || undefined}>
            <FieldLabel htmlFor="email">Email</FieldLabel>
            <Input
              id="email"
              type="email"
              autoComplete="username"
              autoFocus
              aria-invalid={Boolean(emailError) || undefined}
              value={email}
              onChange={(event) => setEmail(event.target.value)}
            />
            <FieldError>{emailError}</FieldError>
          </Field>

          <Field data-invalid={Boolean(passwordError) || undefined}>
            <FieldLabel htmlFor="password">Password</FieldLabel>
            <Input
              id="password"
              type="password"
              autoComplete="current-password"
              aria-invalid={Boolean(passwordError) || undefined}
              value={password}
              onChange={(event) => setPassword(event.target.value)}
            />
            <FieldError>{passwordError}</FieldError>
          </Field>

          <Button type="submit" disabled={login.isPending}>
            {login.isPending ? <Spinner data-icon="inline-start" /> : null}
            Continue
          </Button>
        </FieldGroup>
      </form>
    </AuthFrame>
  )
}

function CodeStep({
  redirectTo,
  onBack,
}: {
  redirectTo?: string
  onBack: () => void
}) {
  const [code, setCode] = useState("")
  const queryClient = useQueryClient()
  const router = useRouter()

  const verify = useMutation({
    mutationFn: (value: string) =>
      unwrap(api.POST("/auth/login/totp", { body: { code: value } })),
    onSuccess: (me) => {
      queryClient.setQueryData(meQuery.queryKey, me)
      router.history.push(safePath(redirectTo))
    },
    // A code works once, so a wrong one is cleared for the next try.
    onError: () => setCode(""),
  })

  function submit(event: FormEvent) {
    event.preventDefault()

    if (code.length === CODE_LENGTH) {
      verify.mutate(code)
    }
  }

  return (
    <AuthFrame
      title="Enter your code"
      description="Open your authenticator app and type the 6-digit code it shows for Kaze."
    >
      <form onSubmit={submit} noValidate>
        <FieldGroup className="gap-6">
          {verify.isError ? (
            <Alert variant="destructive">
              <AlertTitle>That code did not work</AlertTitle>
              <AlertDescription>{messageOf(verify.error)}</AlertDescription>
            </Alert>
          ) : null}

          <Field>
            <FieldLabel htmlFor="code">Code</FieldLabel>
            <InputOTP
              id="code"
              maxLength={CODE_LENGTH}
              autoFocus
              value={code}
              onChange={setCode}
              onComplete={(value: string) => verify.mutate(value)}
              disabled={verify.isPending}
            >
              <InputOTPGroup>
                {Array.from({ length: CODE_LENGTH }, (_, index) => (
                  <InputOTPSlot key={index} index={index} />
                ))}
              </InputOTPGroup>
            </InputOTP>
            <FieldDescription>
              A new code appears every 30 seconds.
            </FieldDescription>
          </Field>

          <div className="flex flex-wrap items-center gap-3">
            <Button type="submit" disabled={verify.isPending}>
              {verify.isPending ? <Spinner data-icon="inline-start" /> : null}
              Sign in
            </Button>
            <Button
              type="button"
              variant="ghost"
              onClick={onBack}
              disabled={verify.isPending}
            >
              Use another account
            </Button>
          </div>
        </FieldGroup>
      </form>
    </AuthFrame>
  )
}
