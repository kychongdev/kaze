import js from '@eslint/js'
import globals from 'globals'
import reactHooks from 'eslint-plugin-react-hooks'
import reactRefresh from 'eslint-plugin-react-refresh'
import tseslint from 'typescript-eslint'
import { defineConfig, globalIgnores } from 'eslint/config'

export default defineConfig([
  globalIgnores(['dist']),
  {
    files: ['**/*.{ts,tsx}'],
    extends: [
      js.configs.recommended,
      tseslint.configs.recommended,
      reactHooks.configs.flat.recommended,
      reactRefresh.configs.vite,
    ],
    languageOptions: {
      globals: globals.browser,
    },
    settings: {
      // So Effect Events may be called from useMountEffect, as from useEffect.
      'react-hooks': { additionalEffectHooks: '^useMountEffect$' },
    },
    rules: {
      'react-refresh/only-export-components': 'off',
    },
  },
  {
    // Components do not call effects themselves: see the no-use-effect skill.
    // Hooks in src/lib may, and the shadcn components are left as generated.
    files: ['src/**/*.{ts,tsx}'],
    ignores: ['src/lib/**', 'src/components/ui/**'],
    rules: {
      'no-restricted-imports': [
        'error',
        {
          paths: [
            {
              name: 'react',
              importNames: ['useEffect', 'useLayoutEffect'],
              message:
                'Derive it, do it in an event handler, use a key or a query, or useMountEffect from @/lib/use-mount-effect.',
            },
          ],
        },
      ],
      'no-restricted-syntax': [
        'error',
        {
          // Any name: a default import of react can be called anything.
          selector: 'MemberExpression[property.name=/^use(Layout)?Effect$/]',
          message:
            'Derive it, do it in an event handler, use a key or a query, or useMountEffect from @/lib/use-mount-effect.',
        },
      ],
    },
  },
])
