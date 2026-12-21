// The slice of the Trusted Types API SafeHtml.vue uses (not yet in
// TypeScript's DOM library).
interface TrustedHTMLPolicy {
  createHTML(input: string): unknown;
}

interface Window {
  trustedTypes?: {
    createPolicy(name: string, rules: { createHTML: (input: string) => string }): TrustedHTMLPolicy;
  };
}
