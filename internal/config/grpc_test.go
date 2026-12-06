package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGRPCAddressPrecedence(t *testing.T) {
	for _, tt := range []struct {
		name  string
		json  string
		flags []string
		env   map[string]string
		want  string
	}{
		{name: "default", json: `{}`, want: ""},
		{name: "JSON", json: `{"grpc_server_address":":9091"}`, want: ":9091"},
		{name: "flag", json: `{"grpc_server_address":":9091"}`, flags: []string{"-grpc-address", ":9092"}, want: ":9092"},
		{name: "environment", json: `{"grpc_server_address":":9091"}`, flags: []string{"-grpc-address", ":9092"}, env: map[string]string{"GRPC_SERVER_ADDRESS": ":9093"}, want: ":9093"},
		{name: "disabled", json: `{"grpc_server_address":":9091"}`, flags: []string{"-grpc-address="}, want: ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			args := append([]string{"shortener", "-c", writeConfigFile(t, tt.json)}, tt.flags...)
			withTestFlagsAndEnv(t, args, tt.env)
			require.NoError(t, ParseFlags())
			require.Equal(t, tt.want, Conf.GRPCAddr)
		})
	}
}
