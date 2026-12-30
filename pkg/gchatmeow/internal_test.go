package gchatmeow

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.mau.fi/mautrix-googlechat/pkg/gchatmeow/proto"
)

func TestChunkParser(t *testing.T) {
	// The length is in UTF-16 code units: the emoji counts as two.
	stream := []byte("4\na🎆b2\n\nx")
	var parser chunkParser
	var chunks []string
	for i := range stream {
		got, err := parser.push(stream[i : i+1])
		require.NoError(t, err)
		chunks = append(chunks, got...)
	}
	assert.Equal(t, []string{"a🎆b", "\nx"}, chunks)
	_, err := (&chunkParser{}).push([]byte("nonsense\n"))
	assert.Error(t, err)
}

func TestDecodePBLite(t *testing.T) {
	var resp proto.StreamEventsResponse
	// Unknown fields and values of the wrong type are ignored, high field
	// numbers can be in a trailing object and int64s can be strings.
	err := DecodePBLite([]byte(`[[[null,null,["dm1"]],null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,"unknown",{"99":"x"}],5,"extra"]`), &resp)
	require.NoError(t, err)
	assert.Equal(t, "dm1", resp.GetEvent().GetGroupId().GetDmId().GetDmId())
	assert.Nil(t, resp.SampleId)
	var revision proto.WriteRevision
	require.NoError(t, DecodePBLite([]byte(`["1700000000000000",{"2":4}]`), &revision))
	assert.Equal(t, int64(1700000000000000), revision.GetTimestamp())
	assert.Equal(t, int64(4), revision.GetPrevTimestamp())
	assert.Error(t, DecodePBLite([]byte(`{}`), &resp))
}

func TestPublicAddressesOnly(t *testing.T) {
	for _, address := range []string{"127.0.0.1:443", "10.0.0.1:443", "169.254.169.254:80", "100.64.0.1:443", "[::1]:443", "[fd00::1]:443", "[::ffff:192.168.1.1]:443"} {
		assert.Error(t, publicAddressesOnly("tcp", address, nil), address)
	}
	assert.NoError(t, publicAddressesOnly("tcp", "93.184.215.14:443", nil))
}

func TestAttachmentDownloadRefusesPrivateHosts(t *testing.T) {
	client := NewClient(Cookies{}, "")
	_, err := client.Download(context.Background(), "https://127.0.0.1:1/x", 10)
	assert.ErrorContains(t, err, "non-public address")
}
