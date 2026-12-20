package quota

// Reporter is what the runner and the guard call when something failed or fell back (a switch that failed, a state that could not be saved, a guard
// configuration that is unreadable). `cause` is a fixed phrase: the error itself is not passed, since it can name an account or a profile, which must
// not leave the machine. The package imports nothing of the program, so it cannot report to Sentry itself: the server injects its reporter into the
// runner and the guard (SetReport) once, before either starts. nil (the default, and the tests') drops the report. `warning` is true for a degradation
// the package recovers from by itself. The reporter belongs to one runner or guard and is never swapped afterwards, so a still-draining runner of one
// test cannot race the next start over a shared global.
type Reporter func(cause string, warning bool)
