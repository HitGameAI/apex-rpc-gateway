/*
 * @Description: reflection 可替换的 FileDescriptor 注册表
 *
 * GlobalFiles / GlobalTypes 在进程内不可卸载。网关若先通过静态 import 或旧版
 * reflection 注册了某 proto，Core 升级后字段线格式变化（如 Int32Value → optional
 * int32）时，继续用 GlobalFiles 里的旧描述符会导致 JSON 能解、但 gRPC 发出错误
 * wire type，下游静默丢字段。
 *
 * 动态 HTTP handler 一律优先使用本文件维护的 dynamicFiles（可按 reflection
 * 快照整体重建），GlobalFiles 仅作依赖回退与兼容。
 */

package grpc

import (
	"fmt"

	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

// fallbackResolver 优先查 dynamicFiles，再回退 GlobalFiles（googleapis 等公共依赖）。
type fallbackResolver struct {
	primary *protoregistry.Files
}

func (r fallbackResolver) FindFileByPath(path string) (protoreflect.FileDescriptor, error) {
	if r.primary != nil {
		if fd, err := r.primary.FindFileByPath(path); err == nil {
			return fd, nil
		}
	}
	return protoregistry.GlobalFiles.FindFileByPath(path)
}

func (r fallbackResolver) FindDescriptorByName(name protoreflect.FullName) (protoreflect.Descriptor, error) {
	if r.primary != nil {
		if d, err := r.primary.FindDescriptorByName(name); err == nil {
			return d, nil
		}
	}
	return protoregistry.GlobalFiles.FindDescriptorByName(name)
}

// rebuildDynamicFiles 用当前 reflection 快照重建可替换的 Files 注册表。
// 与 GlobalFiles 解耦，版本变更时可整体换新，避免卡在不可变的旧描述符上。
func rebuildDynamicFiles(fileDescriptors map[string]*descriptorpb.FileDescriptorProto) (*protoregistry.Files, int, error) {
	files := new(protoregistry.Files)
	if len(fileDescriptors) == 0 {
		return files, 0, nil
	}

	remaining := make(map[string]*descriptorpb.FileDescriptorProto, len(fileDescriptors))
	for name, fdp := range fileDescriptors {
		remaining[name] = fdp
	}

	registered := 0
	resolver := fallbackResolver{primary: files}
	for len(remaining) > 0 {
		progress := false
		for name, fdp := range remaining {
			ok := func() (succeeded bool) {
				defer func() { _ = recover() }()
				fd, err := protodesc.NewFile(fdp, resolver)
				if err != nil {
					return false
				}
				if err := files.RegisterFile(fd); err != nil {
					return false
				}
				// 尽量补注册到 GlobalTypes，供 PopulateFieldFromPath 查枚举；
				// 已存在的类型无法替换，handler 本身已用 dynamicFiles 描述符，不受影响。
				registerFileTypes(fd)
				return true
			}()
			if ok {
				registered++
				delete(remaining, name)
				progress = true
			}
		}
		if !progress {
			var missing []string
			for name := range remaining {
				missing = append(missing, name)
			}
			return files, registered, fmt.Errorf("无法解析依赖的 proto 文件: %v", missing)
		}
	}
	return files, registered, nil
}

// findServiceDescriptor 优先从 reflection dynamicFiles 查找服务描述符。
func findServiceDescriptor(fullName protoreflect.FullName) (protoreflect.ServiceDescriptor, error) {
	reflectionRegistry.mu.RLock()
	files := reflectionRegistry.files
	reflectionRegistry.mu.RUnlock()

	if files != nil {
		if desc, err := files.FindDescriptorByName(fullName); err == nil {
			if svc, ok := desc.(protoreflect.ServiceDescriptor); ok {
				return svc, nil
			}
		}
	}
	desc, err := protoregistry.GlobalFiles.FindDescriptorByName(fullName)
	if err != nil {
		return nil, err
	}
	svc, ok := desc.(protoreflect.ServiceDescriptor)
	if !ok {
		return nil, fmt.Errorf("%s 不是 ServiceDescriptor", fullName)
	}
	return svc, nil
}
