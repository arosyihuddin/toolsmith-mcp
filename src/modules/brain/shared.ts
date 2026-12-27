export class ProjectError extends Error {
  constructor(
    message: string,
    readonly status = 400,
  ) {
    super(message);
  }
}

// ---- secrets never belong in shared notes -------------------------------
export function redactSecrets(text: string): string {
  return String(text)
    .replace(/\b(Bearer|Basic)\s+[A-Za-z0-9._~+\/=-]{8,}/gi, "$1 ••••")
    .replace(/\b((?:api[_-]?)?(?:key|token|secret|password|passwd|pwd)s?\s*[=:]\s*)(["']?)[^\s"']{4,}\2/gi, "$1••••")
    .replace(/\b(gh[pousr]_|sk-|xox[abp]-|AKIA)[A-Za-z0-9_-]{8,}/g, "$1••••")
    // Long hex strings are usually keys; 40 hex characters is a git commit hash, which notes cite often.
    .replace(/\b[a-f0-9]{32,}\b/gi, (hex) => (hex.length === 40 ? hex : "••••"));
}
