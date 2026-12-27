import pkg from "../../package.json" with { type: "json" };

/** Toolsmith's own version, from package.json (inlined at build time). */
export const TOOLSMITH_VERSION: string = typeof pkg.version === "string" ? pkg.version : "0.0.0";
