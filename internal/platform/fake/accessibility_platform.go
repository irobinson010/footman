package fake

import (
	"context"

	"github.com/irobinson010/footman/internal/platform"
)

// The fake platform implements the optional platform.Accessibility and
// platform.PointerClick (ADR-0046) by delegating to p.A11y.
var (
	_ platform.Accessibility  = (*Platform)(nil)
	_ platform.PointerClick   = (*Platform)(nil)
	_ platform.UnsavedChanges = (*Platform)(nil)
)

// FocusedUnsaved implements platform.UnsavedChanges: unknown until a test
// calls A11y.SetUnsaved.
func (p *Platform) FocusedUnsaved(context.Context) (unsaved, known bool) {
	return p.A11y.unsaved()
}

// Focused implements platform.Accessibility.
func (p *Platform) Focused(ctx context.Context) (platform.Element, error) {
	return p.A11y.Focused(ctx)
}

// Actionable implements platform.Accessibility.
func (p *Platform) Actionable(ctx context.Context, q platform.ActionableQuery) (platform.ActionableResult, error) {
	return p.A11y.Actionable(ctx, q)
}

// Element implements platform.Accessibility.
func (p *Platform) Element(ctx context.Context, ref platform.ElementRef) (platform.Element, error) {
	return p.A11y.Element(ctx, ref)
}

// Subscribe implements platform.Accessibility.
func (p *Platform) Subscribe(ctx context.Context) (<-chan platform.AccessibilityEvent, error) {
	return p.A11y.Subscribe(ctx)
}

// TextLen implements platform.Accessibility.
func (p *Platform) TextLen(ctx context.Context, ref platform.ElementRef) (int, error) {
	return p.A11y.TextLen(ctx, ref)
}

// ReadText implements platform.Accessibility.
func (p *Platform) ReadText(ctx context.Context, ref platform.ElementRef, r platform.TextRange) (string, error) {
	return p.A11y.ReadText(ctx, ref, r)
}

// TextAt implements platform.Accessibility.
func (p *Platform) TextAt(ctx context.Context, ref platform.ElementRef, offset int, g platform.Granularity) (string, platform.TextRange, error) {
	return p.A11y.TextAt(ctx, ref, offset, g)
}

// Caret implements platform.Accessibility.
func (p *Platform) Caret(ctx context.Context, ref platform.ElementRef) (int, error) {
	return p.A11y.Caret(ctx, ref)
}

// SetCaret implements platform.Accessibility.
func (p *Platform) SetCaret(ctx context.Context, ref platform.ElementRef, offset int) error {
	return p.A11y.SetCaret(ctx, ref, offset)
}

// Selection implements platform.Accessibility.
func (p *Platform) Selection(ctx context.Context, ref platform.ElementRef) (platform.TextRange, bool, error) {
	return p.A11y.Selection(ctx, ref)
}

// SetSelection implements platform.Accessibility.
func (p *Platform) SetSelection(ctx context.Context, ref platform.ElementRef, r platform.TextRange) error {
	return p.A11y.SetSelection(ctx, ref, r)
}

// ScrollTextIntoView implements platform.Accessibility.
func (p *Platform) ScrollTextIntoView(ctx context.Context, ref platform.ElementRef, r platform.TextRange) error {
	return p.A11y.ScrollTextIntoView(ctx, ref, r)
}

// InsertText implements platform.Accessibility.
func (p *Platform) InsertText(ctx context.Context, ref platform.ElementRef, offset int, text string) error {
	return p.A11y.InsertText(ctx, ref, offset, text)
}

// DeleteText implements platform.Accessibility.
func (p *Platform) DeleteText(ctx context.Context, ref platform.ElementRef, r platform.TextRange) error {
	return p.A11y.DeleteText(ctx, ref, r)
}

// Actions implements platform.Accessibility.
func (p *Platform) Actions(ctx context.Context, ref platform.ElementRef) ([]string, error) {
	return p.A11y.Actions(ctx, ref)
}

// Do implements platform.Accessibility.
func (p *Platform) Do(ctx context.Context, ref platform.ElementRef, action string) error {
	return p.A11y.Do(ctx, ref, action)
}

// Focus implements platform.Accessibility.
func (p *Platform) Focus(ctx context.Context, ref platform.ElementRef) error {
	return p.A11y.Focus(ctx, ref)
}

// ScrollTo implements platform.Accessibility.
func (p *Platform) ScrollTo(ctx context.Context, ref platform.ElementRef) error {
	return p.A11y.ScrollTo(ctx, ref)
}

// Click implements platform.PointerClick.
func (p *Platform) Click(ctx context.Context, ref platform.ElementRef) error {
	return p.A11y.Click(ctx, ref)
}
