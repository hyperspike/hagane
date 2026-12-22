export const url = process.env.APP_URL ?? "http://localhost";

export function token(): string | undefined {
  return process.env["APP_TOKEN"];
}

export function viteMode() {
  return import.meta.env.VITE_MODE;
}

export function load() {
  const { APP_DEBUG, APP_PORT: port, APP_HOST = "0.0.0.0" } = process.env;
  return { APP_DEBUG, port, APP_HOST };
}

export function exportChild() {
  process.env.APP_CHILD = "1";
  delete process.env.APP_OLD;
}

export function deno() {
  return Deno.env.get("DENO_VAR");
}

export function computed(name: string) {
  return process.env[name];
}
