package provider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cloud-infinitecompute/terraform-provider-infinitecompute/internal/api"
)

// pollEvery is a variable so tests can poll fast.
var pollEvery = 5 * time.Second

// clientFrom is the Configure step every resource and data source shares.
func clientFrom(data any, diags *diag.Diagnostics) *api.Client {
	if data == nil {
		return nil // the provider isn't configured yet (validation)
	}
	c, ok := data.(*api.Client)
	if !ok {
		diags.AddError("Unexpected provider data", fmt.Sprintf("expected *api.Client, got %T", data))
	}
	return c
}

// waitFor polls check every pollEvery until it reports done, fails, or the
// context ends. check returns done=true when the wait is over.
func waitFor(ctx context.Context, timeout time.Duration, what string, check func() (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		done, err := check()
		if err != nil || done {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("timed out after %s waiting for %s", timeout, what)
		case <-time.After(pollEvery):
		}
	}
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func asError(err error, target **api.Error) bool { return errors.As(err, target) }

// rfc3339 is an API time as a string, null when the API gives none.
func rfc3339(t *time.Time) types.String {
	if t == nil {
		return types.StringNull()
	}
	return types.StringValue(t.UTC().Format(time.RFC3339))
}

// widen keeps the decimal digits the API sent: float64(float32(503.61)) is 503.6099853515625.
func widen(f float32) float64 {
	v, _ := strconv.ParseFloat(strconv.FormatFloat(float64(f), 'g', -1, 32), 64)
	return v
}

// oneOf validates a string attribute against a fixed list.
type oneOf []string

func (o oneOf) Description(context.Context) string {
	return "one of " + strings.Join(o, ", ")
}

func (o oneOf) MarkdownDescription(ctx context.Context) string { return o.Description(ctx) }

func (o oneOf) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	v := req.ConfigValue
	if !v.IsNull() && !v.IsUnknown() && !slices.Contains(o, v.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid value",
			fmt.Sprintf("%q: must be %s.", v.ValueString(), o.Description(ctx)))
	}
}
