package frameinterp

import (
	"fmt"

	"nahida.live/desktop/internal/tools/frameswap"
)

// phaseExpr is the expression of the clock's phase inside its frame range,
// whose integer part is the frame shown minus the start.
func phaseExpr(c *frameswap.Clock) string {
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
