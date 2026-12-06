/**
 * Returns a short label such as "Firefox on Linux" for a User-Agent string.
 * This is a simple best effort match for the sessions table, not a full parser.
 */
export function describeUserAgent(ua: string): string {
  if (!ua) return "Unknown device";
  // Order matters: Edge and Opera also contain "Chrome", Chrome also contains "Safari".
  const browsers: [RegExp, string][] = [
    [/Edg(e|A|iOS)?\//, "Edge"],
    [/OPR\/|Opera/, "Opera"],
    [/Firefox\/|FxiOS\//, "Firefox"],
    [/Chrome\/|CriOS\//, "Chrome"],
    [/Safari\//, "Safari"],
    [/curl\//i, "curl"],
  ];
  // Order matters: Android UAs contain "Linux", iOS UAs contain "like Mac OS X".
  const systems: [RegExp, string][] = [
    [/Android/, "Android"],
    [/iPhone|iPad|iPod/, "iOS"],
    [/Windows/, "Windows"],
    [/Mac OS X|Macintosh/, "macOS"],
    [/CrOS/, "ChromeOS"],
    [/Linux|X11/, "Linux"],
  ];
  const browser = browsers.find(([re]) => re.test(ua))?.[1];
  const system = systems.find(([re]) => re.test(ua))?.[1];
  if (browser && system) return `${browser} on ${system}`;
  return browser ?? system ?? "Unknown device";
}
