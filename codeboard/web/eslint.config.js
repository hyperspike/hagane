import pluginVue from 'eslint-plugin-vue'
import { defineConfigWithVueTs, vueTsConfigs } from '@vue/eslint-config-typescript'

export default defineConfigWithVueTs(
  { ignores: ['node_modules/**', 'src/api/schema.d.ts', '../internal/**'] },
  pluginVue.configs['flat/recommended'],
  vueTsConfigs.recommended,
  {
    rules: {
      // Untrusted text must never become markup.
      'vue/no-v-html': 'error',
      'vue/multi-word-component-names': 'off',
      'vue/max-attributes-per-line': 'off',
      'vue/singleline-html-element-content-newline': 'off',
      'vue/multiline-html-element-content-newline': 'off',
      'vue/html-self-closing': 'off',
      'vue/html-closing-bracket-newline': 'off',
      'vue/html-indent': 'off',
      'no-eval': 'error',
      'no-implied-eval': 'error',
      'no-new-func': 'error',
      'no-restricted-syntax': [
        'error',
        { selector: "NewExpression[callee.name='Worker']", message: 'Web workers are blocked by the CSP.' },
        { selector: "MemberExpression[property.name='innerHTML']", message: 'Render untrusted text as text.' },
        { selector: "MemberExpression[property.name='outerHTML']", message: 'Render untrusted text as text.' },
        { selector: "CallExpression[callee.property.name='insertAdjacentHTML']", message: 'Render untrusted text as text.' },
      ],
      'no-restricted-globals': [
        'error',
        { name: 'localStorage', message: 'Keep session state in memory.' },
        { name: 'sessionStorage', message: 'Keep session state in memory.' },
      ],
    },
  },
  {
    files: ['**/*.vue'],
    rules: {
      // CSP style-src 'self': no style attributes, no string style bindings.
      'vue/no-restricted-static-attribute': ['error', { key: 'style', message: 'Use a class: the CSP forbids style attributes.' }],
      'vue/no-restricted-v-bind': ['error', { argument: 'style', message: 'Use classes: the CSP forbids style attributes.' }],
    },
  },
)
