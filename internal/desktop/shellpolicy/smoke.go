package shellpolicy

import "time"

// SmokeTimeout bounds a shell's smoke run (`ccdad app --smoke` on Windows,
// `ccdad-desktop --smoke` on Linux). A page that never fires its load event
// is a failure, not a hang.
const SmokeTimeout = 30 * time.Second
