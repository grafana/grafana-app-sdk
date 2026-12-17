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
