// Package theme holds lode's colours and styles. Every colour is a
// lipgloss.AdaptiveColor so the UI works on light and dark terminals.
package theme

import (
	"github.com/charmbracelet/lipgloss"

	"github.com/aurelius15/lode/internal/config"
)

// Palette.
var (
	fg        = lipgloss.AdaptiveColor{Light: "#1F2328", Dark: "#E6EDF3"}
	dim       = lipgloss.AdaptiveColor{Light: "#6E7781", Dark: "#8B949E"}
	border    = lipgloss.AdaptiveColor{Light: "#AFB8C1", Dark: "#484F58"}
	accent    = lipgloss.AdaptiveColor{Light: "#0969DA", Dark: "#58A6FF"}
	green     = lipgloss.AdaptiveColor{Light: "#1A7F37", Dark: "#3FB950"}
	red       = lipgloss.AdaptiveColor{Light: "#CF222E", Dark: "#F85149"}
	amber     = lipgloss.AdaptiveColor{Light: "#9A6700", Dark: "#D29922"}
	blue      = lipgloss.AdaptiveColor{Light: "#0550AE", Dark: "#79C0FF"}
	selBg     = lipgloss.AdaptiveColor{Light: "#DDF4FF", Dark: "#1F3A5F"}
	barBg     = lipgloss.AdaptiveColor{Light: "#EAEEF2", Dark: "#21262D"}
	white     = lipgloss.AdaptiveColor{Light: "#FFFFFF", Dark: "#FFFFFF"}
	black     = lipgloss.AdaptiveColor{Light: "#000000", Dark: "#000000"}
	prodBg    = lipgloss.AdaptiveColor{Light: "#CF222E", Dark: "#8E1519"}
	stageBg   = lipgloss.AdaptiveColor{Light: "#D4A72C", Dark: "#9E6A03"}
	devBg     = lipgloss.AdaptiveColor{Light: "#0969DA", Dark: "#0D419D"}
	neutralBg = barBg
)

// Theme is the set of styles used by the UI.
type Theme struct {
	Text      lipgloss.Style
	Dim       lipgloss.Style
	Bold      lipgloss.Style
	Accent    lipgloss.Style
	Border    lipgloss.Style
	Title     lipgloss.Style
	Group     lipgloss.Style
	Selected  lipgloss.Style
	Key       lipgloss.Style
	OK        lipgloss.Style
	Fail      lipgloss.Style
	Warn      lipgloss.Style
	Unknown   lipgloss.Style
	Error     lipgloss.Style
	StatusBar lipgloss.Style
	HelpBox   lipgloss.Style
	TabActive lipgloss.Style
	TabIdle   lipgloss.Style
	ReadOnly  lipgloss.Style
}

// New returns the default theme.
func New() *Theme {
	return &Theme{
		Text:      lipgloss.NewStyle().Foreground(fg),
		Dim:       lipgloss.NewStyle().Foreground(dim),
		Bold:      lipgloss.NewStyle().Foreground(fg).Bold(true),
		Accent:    lipgloss.NewStyle().Foreground(accent),
		Border:    lipgloss.NewStyle().Foreground(border),
		Title:     lipgloss.NewStyle().Foreground(fg).Bold(true),
		Group:     lipgloss.NewStyle().Foreground(dim).Bold(true),
		Selected:  lipgloss.NewStyle().Background(selBg).Foreground(fg).Bold(true),
		Key:       lipgloss.NewStyle().Foreground(accent).Bold(true),
		OK:        lipgloss.NewStyle().Foreground(green),
		Fail:      lipgloss.NewStyle().Foreground(red),
		Warn:      lipgloss.NewStyle().Foreground(amber),
		Unknown:   lipgloss.NewStyle().Foreground(dim),
		Error:     lipgloss.NewStyle().Foreground(red),
		StatusBar: lipgloss.NewStyle().Foreground(fg).Background(barBg),
		HelpBox: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(accent).
			Padding(0, 2),
		TabActive: lipgloss.NewStyle().Bold(true).Underline(true),
		TabIdle:   lipgloss.NewStyle(),
		ReadOnly:  lipgloss.NewStyle().Bold(true).Reverse(true),
	}
}

// Header returns the header bar style for an env: prod red, stage amber,
// dev blue, local and none neutral.
func (t *Theme) Header(env config.Env) lipgloss.Style {
	switch env {
	case config.EnvProd:
		return lipgloss.NewStyle().Background(prodBg).Foreground(white)
	case config.EnvStage:
		return lipgloss.NewStyle().Background(stageBg).Foreground(black)
	case config.EnvDev:
		return lipgloss.NewStyle().Background(devBg).Foreground(white)
	default:
		return lipgloss.NewStyle().Background(neutralBg).Foreground(fg)
	}
}

// EnvBadge returns the style of the env label in lists.
func (t *Theme) EnvBadge(env config.Env) lipgloss.Style {
	switch env {
	case config.EnvProd:
		return lipgloss.NewStyle().Foreground(red).Bold(true)
	case config.EnvStage:
		return lipgloss.NewStyle().Foreground(amber).Bold(true)
	case config.EnvDev:
		return lipgloss.NewStyle().Foreground(blue)
	default:
		return lipgloss.NewStyle().Foreground(dim)
	}
}
