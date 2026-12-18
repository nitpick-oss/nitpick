package review

import (
	"context"
	"fmt"

	"github.com/nitpick-oss/nitpick/internal/telemetry"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// tracer is the engine's tracer, or one that records nothing. Engines are built
// by hand in places, so an unset field has to mean "off" and not a nil call.
func (e *Engine) tracer() telemetry.Tracer { return telemetry.OrNoop(e.Tracer) }

// stage opens a span for one pipeline stage and returns the context to run it
// under. The context is the point: model calls made with it nest under the
// stage in the trace, which a span opened and closed around the call would not
// do.
func (e *Engine) stage(ctx context.Context, name string) (context.Context, func(error)) {
	ctx, span := e.tracer().Start(ctx, "stage."+name, telemetry.KindStage, telemetry.String("nitpick.stage", name))
	return ctx, span.End
}

// runSessionID returns a stable session identifier for a review target without
// carrying branch names or change content.
func runSessionID(ref vcs.Ref) string {
	if ref.Owner == "" || ref.Repo == "" {
		return ""
	}
	if ref.Number > 0 {
		return fmt.Sprintf("%s/%s#%d", ref.Owner, ref.Repo, ref.Number)
	}
	return ref.Owner + "/" + ref.Repo
}

// runAttrs names the run without carrying any of the change's content.
func runAttrs(ref vcs.Ref) []telemetry.Attr {
	attrs := []telemetry.Attr{telemetry.String("nitpick.operation", "review")}
	if ref.Owner != "" && ref.Repo != "" {
		attrs = append(attrs, telemetry.String("nitpick.repository", ref.Owner+"/"+ref.Repo))
	}
	if ref.Number > 0 {
		attrs = append(attrs, telemetry.Int("nitpick.pull_request", ref.Number))
	}
	if sid := runSessionID(ref); sid != "" {
		attrs = append(attrs,
			telemetry.String(telemetry.AttrSessionID, sid),
			telemetry.String(telemetry.AttrLangfuseSessionID, sid),
		)
	}
	return attrs
}
