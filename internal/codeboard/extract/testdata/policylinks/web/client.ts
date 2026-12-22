export function canView(): string[] {
  return ["/v1/data/authz/allow", 'App::Action::"view"'];
}
