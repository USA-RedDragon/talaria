package service_test

// Shared string constants for the tests of this package. goconst counts the literals of the whole
// package, so a literal that three tests repeat fails Hub Go Static Checks. A new test reuses a
// constant from here, or adds one here.
const sourceCron = "cron"
