package web_test

import (
	"context"

	"github.com/chromedp/chromedp"
)

// browserCapture retains an action result while composing a sequence of steps.
func browserCapture[T any](dst *T, action chromedp.Action[T]) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		value, err := action(ctx, target)
		if err == nil {
			*dst = value
		}
		return err
	})
}
func browserEvaluate[T any](expr string, dst *T) chromedp.Action[chromedp.Void] {
	return browserCapture(dst, chromedp.Evaluate[T](expr))
}
