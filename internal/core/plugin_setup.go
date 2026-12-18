package core

import "context"

type pluginSetupReportKey struct{}

// WithPluginSetupReport returns a context whose grants report the output of
// each plugin's plugin setup to fn: the plugin's name, the output (its tail)
// and the exit code of the last command that ran (-1 when none could run).
func WithPluginSetupReport(ctx context.Context, fn func(plugin, output string, exitCode int)) context.Context {
	return context.WithValue(ctx, pluginSetupReportKey{}, fn)
}

// PluginSetupReport reports the output of a plugin setup to the callback of
// ctx (WithPluginSetupReport), if any.
func PluginSetupReport(ctx context.Context, plugin, output string, exitCode int) {
	if fn, ok := ctx.Value(pluginSetupReportKey{}).(func(string, string, int)); ok && fn != nil {
		fn(plugin, output, exitCode)
	}
}
