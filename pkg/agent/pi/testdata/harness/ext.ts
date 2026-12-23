// Harness extension for the pi fixture-refresh capture (REFRESH.md):
// appends one custom entry when the session is first renamed (the
// entry_appended fixture record) and throws once on the tool-call
// turn's end (the extension_error fixture record — a generic-event
// handler error, which is how pi 1.10.0 surfaces extension errors on
// the RPC stream; the 1.8.0-era capture reached the same record
// through tool_call, which 1.10.0 now lets propagate into the tool
// result instead).
export default function (pi) {
  let appended = false;
  pi.on("session_info_changed", async () => {
    if (appended) return;
    appended = true;
    pi.appendEntry("my-extension", { count: 1 });
  });
  pi.on("turn_end", async (event) => {
    // The boom marker: the tool-call turn's end (the run's first
    // turn_end carries the bash toolcall). One record, mid-run.
    const marker = JSON.stringify(event && event.message ? event.message : "");
    if (marker.includes('"type":"toolCall"') && marker.includes('"name":"bash"')) {
      throw new Error("boom");
    }
  });
}
