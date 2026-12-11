// 1530-plugin-host-stub.mjs — the probe's stand-in for the opencode
// host's "@opencode/plugin" module. Inside the pinned opencode binary
// the loader intercepts this import (the plugin's own header: "the
// HOST-provided module — the loader intercepts the import; no
// node_modules, no install"); the probe runs under plain node, so it
// registers a resolve hook (1530-plugin-resolve-hook.mjs) that maps
// the bare specifier here. Plugin.define is a passthrough: the
// definition object the plugin spreads into its default export
// passes through unchanged, so setup(ctx) and server() — the two
// generation arms — are exercised exactly as the real host would.

export const Plugin = { define: (definition) => definition }
