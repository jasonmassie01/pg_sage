import { readFileSync } from 'node:fs'
import { rule } from './scripts/test-policy.mjs'
import js from '@eslint/js'
import globals from 'globals'
import reactHooks from 'eslint-plugin-react-hooks'
import reactRefresh from 'eslint-plugin-react-refresh'
import { defineConfig, globalIgnores } from 'eslint/config'

const historical = JSON.parse(readFileSync(new URL('./.wording-tests.json', import.meta.url)))
const testFiles = ['src/**/*.test.js', 'src/**/*.test.jsx']

export default defineConfig([
  globalIgnores(['dist']),
  {
    files: testFiles,
    plugins: { behavior: { rules: { lookup: rule(historical) } } },
    rules: { 'behavior/lookup': 'error' },
  },
  {
    files: testFiles,
    ignores: [...new Set(historical.map(row => row[0]))],
    rules: {
      'no-restricted-syntax': ['error', {
        selector: 'CallExpression[callee.property.name=/^(getByText|queryByText|findByText)$/]' +
          '[arguments.0.type="Literal"][arguments.0.value=/^\\S+(?:\\s+\\S+){4}/]',
        message: 'Find controls by role, label or test ID.',
      }],
    },
  },
  {
    files: ['**/*.{js,jsx}'],
    extends: [
      js.configs.recommended,
      reactHooks.configs.flat.recommended,
      reactRefresh.configs.vite,
    ],
    languageOptions: {
      ecmaVersion: 2020,
      globals: globals.browser,
      parserOptions: {
        ecmaVersion: 'latest',
        ecmaFeatures: { jsx: true },
        sourceType: 'module',
      },
    },
    rules: {
      'no-unused-vars': ['error', { varsIgnorePattern: '^[A-Z_]' }],
    },
  },
  {
    files: ['scripts/**/*.mjs'],
    extends: [js.configs.recommended],
    languageOptions: { ecmaVersion: 'latest', globals: globals.node, sourceType: 'module' },
  },
])
