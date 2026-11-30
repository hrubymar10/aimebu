package answer

// ReportBugHint is the line that ends an error an agent's toolbox returns when the error is not one the agent is expected to correct itself
// (see internal/agenttools: the tool result path adds it by error class). The held-answer notes of the store use it for the same reason.
const ReportBugHint = "If this looks wrong, or it blocks you and no tool can fix it, report it with report_bug."
