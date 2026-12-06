/** Helpers for the login redirect. Pure functions, easy to test. */

/**
 * Returns a safe in-app path from the `next` query parameter.
 * Only paths on this origin are allowed. Anything else gives "/".
 * This blocks open redirects such as "//evil.example" or "https://evil.example".
 */
export function safeNext(next: string | null | undefined): string {
  if (!next || !next.startsWith("/") || next.startsWith("//") || next.startsWith("/\\")) {
    return "/";
  }
  if (next === "/login" || next.startsWith("/login?") || next.startsWith("/login/")) {
    return "/";
  }
  return next;
}

/** Returns the login URL that brings the user back to `path` after login. */
export function loginPath(path: string): string {
  const next = safeNext(path);
  return next === "/" ? "/login" : `/login?next=${encodeURIComponent(next)}`;
}
