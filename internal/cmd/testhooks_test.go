package cmd

// afRequirePython3 is CI's switch that turns a missing python3 into a failure for the tests that
// run perfeval. Both TestMains set it before the env wipe clears every AF_* variable, and only an
// untagged file is compiled into both of their builds.
var afRequirePython3 bool
