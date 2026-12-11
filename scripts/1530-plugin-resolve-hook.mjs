// 1530-plugin-resolve-hook.mjs — the module-resolution hook that
// stands in for the opencode host's loader interception. The origin
// plugin imports "@opencode/plugin" (host-provided; there is no
// node_modules and no install — the same file:// in-place posture on
// every generation). Under plain node that bare specifier would fail
// to resolve, so the probe registers this hook before importing the
// plugin and rewrites exactly that one specifier to the passthrough
// stub (1530-plugin-host-stub.mjs). Every other resolution passes
// through untouched.

export async function resolve(specifier, context, nextResolve) {
  if (specifier === "@opencode/plugin") {
    return nextResolve(new URL("./1530-plugin-host-stub.mjs", import.meta.url).href, context)
  }
  return nextResolve(specifier, context)
}
