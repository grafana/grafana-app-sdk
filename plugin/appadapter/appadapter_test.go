package appadapter

import (
	"testing"

	"github.com/stretchr/testify/require"

	pluginv3 "github.com/grafana/grafana-app-sdk/plugin/genproto/grafana/plugin/v3"
)

type dataDiagnosticsApp struct {
	fakeApp
	pluginv3.UnimplementedDataServiceServer
	pluginv3.UnimplementedDiagnosticsServiceServer
}

func TestServeOptsBindsOptionalServices(t *testing.T) {
	app := &dataDiagnosticsApp{}
	opts := ServeOpts(app)
	require.Same(t, app, opts.DataServer)
	require.Same(t, app, opts.DiagnosticsServer)
	require.NotNil(t, opts.AdmissionServer)
	require.NotNil(t, opts.ConversionServer)
	require.NotNil(t, opts.RouteServer)

	opts = ServeOpts(&fakeApp{})
	require.Nil(t, opts.DataServer)
	require.Nil(t, opts.DiagnosticsServer)
}
