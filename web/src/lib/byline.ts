// Who did something. Someone from the forge an issue was imported from is
// no user here, and may share a login with one, so they are always shown
// with where they are from (docs/design/importers.md §5).
import type { PrincipalRef } from "@/api/types";

type Who = Pick<PrincipalRef, "login" | "imported"> | undefined;

/** Whether only an account at the source is known, and no one here. */
export const foreign = (a: Who): boolean => !!a?.imported && a.login === "ghost";

/** The name to show. */
export const nameOf = (a: Who): string => (foreign(a) ? a!.imported!.login : (a?.login ?? "ghost"));

/** "github.com" of an account from there, "" of anyone else. */
export const from = (a: Who): string => a?.imported?.host.replace(/^https?:\/\//, "") ?? "";

/** Whether both are the same person: never on the strength of a login alone. */
export const same = (a: Who, b: Who): boolean =>
  !!a && !!b && foreign(a) === foreign(b) && nameOf(a) === nameOf(b) && (!foreign(a) || a.imported!.host === b.imported!.host) && nameOf(a) !== "ghost";
