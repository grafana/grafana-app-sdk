package appadapter

import (
	"testing"

	pluginproto "github.com/grafana/grafana-plugin-sdk-go/v3/genproto/v3/plugin"
	"github.com/stretchr/testify/require"
)

type dataApp struct {
	fakeApp
	pluginproto.UnimplementedDataServiceServer
}

func TestServeOptsBindsDataService(t *testing.T) {
	app := &dataApp{}
	opts := ServeOpts(app)
	require.Same(t, app, opts.DataServer)
	require.NotNil(t, opts.AdmissionServer)
	require.NotNil(t, opts.ConversionServer)
	require.NotNil(t, opts.RouteServer)

	opts = ServeOpts(&fakeApp{})
	require.Nil(t, opts.DataServer)
}

type dataHealthApp struct {
	fakeApp
	pluginproto.UnimplementedDataServiceServer
	pluginproto.UnimplementedHealthServiceServer
}

func TestHandlersBindsOptionalServices(t *testing.T) {
	app := &dataHealthApp{}
	handlers := Handlers(app)
	require.Same(t, app, handlers.QueryChunkedData)
	require.Same(t, app, handlers.CheckHealth)
	require.NotNil(t, handlers.Admission)
	require.NotNil(t, handlers.Conversion)
	require.NotNil(t, handlers.CallRoute)

	opts := ServeOpts(app)
	require.Same(t, app, opts.HealthServer)

	handlers = Handlers(&fakeApp{})
	require.Nil(t, handlers.QueryChunkedData)
	require.Nil(t, handlers.CheckHealth)
	require.Nil(t, ServeOpts(&fakeApp{}).HealthServer)
}
