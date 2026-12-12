package computeanim

import (
	"fmt"

	"nahida.live/desktop/internal/tools/frameswap"
)

// Accumulators already select the source buffer in the INI, so the shader
// needs just the fraction. Other kernels also select the frame by phase.
func phaseExpr(c *frameswap.Clock) string {
	if c.Accumulator != nil {
		return "$" + c.Accumulator.Variable + " - $" + c.Variable
	}
	if c.Counter != nil {
		return fmt.Sprintf("($%s - (%d)) + (($%s %% %d) / %d)",
			c.Variable, c.Start, c.Counter.Variable, c.Counter.Period, c.Counter.Period)
	}
	return fmt.Sprintf("%s %% %d", c.Rate, c.Frames)
}

func counterPhaseRejection(c *frameswap.Clock) string {
	frames, period := c.Frames, c.Counter.Period

	// 3DMigoto and the shader use float32. The last fractional phase must not round up to the next frame.
	if period < 2 || frames > 1<<20 || float32(frames-1)+float32(period-1)/float32(period) >= float32(frames) {
		return fmt.Sprintf("%d..%d, period %d", c.Start, c.Start+frames-1, period)
	}
	return ""
}
