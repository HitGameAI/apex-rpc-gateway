package grpc

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

func optionalTimeoutFDP(filePath, pkg, msgName string) *descriptorpb.FileDescriptorProto {
	return &descriptorpb.FileDescriptorProto{
		Name:    proto.String(filePath),
		Package: proto.String(pkg),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String(msgName),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name:           proto.String("order_timeout_minutes"),
				Number:         proto.Int32(2),
				Label:          descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:           descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
				JsonName:       proto.String("orderTimeoutMinutes"),
				Proto3Optional: proto.Bool(true),
				OneofIndex:     proto.Int32(0),
			}},
			OneofDecl: []*descriptorpb.OneofDescriptorProto{{
				Name: proto.String("_order_timeout_minutes"),
			}},
		}},
		Syntax: proto.String("proto3"),
	}
}

func wrapperTimeoutFDP(filePath, pkg, msgName string) *descriptorpb.FileDescriptorProto {
	return &descriptorpb.FileDescriptorProto{
		Name:    proto.String(filePath),
		Package: proto.String(pkg),
		Dependency: []string{
			"google/protobuf/wrappers.proto",
		},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String(msgName),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name:     proto.String("order_timeout_minutes"),
				Number:   proto.Int32(2),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".google.protobuf.Int32Value"),
				JsonName: proto.String("orderTimeoutMinutes"),
			}},
		}},
		Syntax: proto.String("proto3"),
	}
}

// TestRebuildDynamicFilesPrefersReflectionOverStaleGlobalFiles 复现收款超时字段丢弃：
// GlobalFiles 已有 Int32Value 版请求时，reflection 升级为 optional int32 后，
// dynamicFiles 必须用新描述符，使 gRPC wire 为 varint 而非 wrapper bytes。
func TestRebuildDynamicFilesPrefersReflectionOverStaleGlobalFiles(t *testing.T) {
	ClearRegistry()
	defer ClearRegistry()

	const (
		filePath    = "test/receive_config_timeout.proto"
		pkg         = "apex.test.timeout"
		msgName     = "SaveReceiveConfigRequest"
		fullMsgName = pkg + "." + msgName
	)

	oldFDP := wrapperTimeoutFDP(filePath, pkg, msgName)
	oldFD, err := protodesc.NewFile(oldFDP, protoregistry.GlobalFiles)
	require.NoError(t, err)
	if _, err := protoregistry.GlobalFiles.FindFileByPath(filePath); err != nil {
		require.NoError(t, protoregistry.GlobalFiles.RegisterFile(oldFD))
	}

	staleMD, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(fullMsgName))
	require.NoError(t, err)
	staleMsg := staleMD.(protoreflect.MessageDescriptor)
	require.Equal(t, protoreflect.MessageKind, staleMsg.Fields().ByName("order_timeout_minutes").Kind())

	files, registered, err := rebuildDynamicFiles(map[string]*descriptorpb.FileDescriptorProto{
		filePath: optionalTimeoutFDP(filePath, pkg, msgName),
	})
	require.NoError(t, err)
	require.Equal(t, 1, registered)

	freshDesc, err := files.FindDescriptorByName(protoreflect.FullName(fullMsgName))
	require.NoError(t, err)
	freshMsg := freshDesc.(protoreflect.MessageDescriptor)
	freshField := freshMsg.Fields().ByName("order_timeout_minutes")
	require.Equal(t, protoreflect.Int32Kind, freshField.Kind())

	msg := dynamicpb.NewMessage(freshMsg)
	require.NoError(t, protojson.Unmarshal([]byte(`{"order_timeout_minutes":10}`), msg))
	require.True(t, msg.Has(freshField))
	require.EqualValues(t, 10, msg.Get(freshField).Int())

	wire, err := proto.Marshal(msg)
	require.NoError(t, err)
	require.Equal(t, []byte{0x10, 0x0a}, wire, "optional int32 应为 varint field2=10")

	staleDyn := dynamicpb.NewMessage(staleMsg)
	require.NoError(t, protojson.Unmarshal([]byte(`{"order_timeout_minutes":10}`), staleDyn))
	staleWire, err := proto.Marshal(staleDyn)
	require.NoError(t, err)
	num, typ, n := protowire.ConsumeTag(staleWire)
	require.Greater(t, n, 0)
	require.Equal(t, protowire.Number(2), num)
	require.Equal(t, protowire.BytesType, typ, "旧 Int32Value 描述符会发出 length-delimited")
}

// TestRegisterFileDescriptorsRebuildsDynamicFilesOnHashChange 验证版本变更时
// registerFileDescriptors 会重建 dynamicFiles，查找拿到新字段类型。
func TestRegisterFileDescriptorsRebuildsDynamicFilesOnHashChange(t *testing.T) {
	ClearRegistry()
	defer ClearRegistry()

	const (
		filePath    = "test/receive_config_timeout_v2.proto"
		pkg         = "apex.test.timeoutv2"
		msgName     = "SaveReceiveConfigRequest"
		fullMsgName = pkg + "." + msgName
	)

	reg, _, mismatched := registerFileDescriptors(map[string]*descriptorpb.FileDescriptorProto{
		filePath: optionalTimeoutFDP(filePath, pkg, msgName),
	})
	require.Equal(t, 1, reg)
	require.Equal(t, 0, mismatched)

	reflectionRegistry.mu.RLock()
	files := reflectionRegistry.files
	reflectionRegistry.mu.RUnlock()
	require.NotNil(t, files)

	md, err := files.FindDescriptorByName(protoreflect.FullName(fullMsgName))
	require.NoError(t, err)
	field := md.(protoreflect.MessageDescriptor).Fields().ByName("order_timeout_minutes")
	require.Equal(t, protoreflect.Int32Kind, field.Kind())

	_, _, mismatched = registerFileDescriptors(map[string]*descriptorpb.FileDescriptorProto{
		filePath: optionalTimeoutFDP(filePath, pkg, msgName),
	})
	require.Equal(t, 0, mismatched)
}
