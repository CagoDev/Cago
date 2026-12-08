package platform

// ticksToNanos converts a counter value at freq ticks per second into
// nanoseconds. It splits ticks into whole seconds and a remainder so that
// large counter values do not overflow, which ticks*1e9/freq would.
func ticksToNanos(ticks, freq int64) int64 {
	const nanosPerSecond = 1_000_000_000
	return ticks/freq*nanosPerSecond + ticks%freq*nanosPerSecond/freq
}
