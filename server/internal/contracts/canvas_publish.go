package contracts

import "github.com/google/uuid"

// CanvasPublishSource 是画布发布命令的完整请求体；团队、作者与文件位置只从服务端解析。
func CanvasPublishSource(body map[string]any) (string, bool) {
	id, ok := StringValue(body, "sourceAssetId")
	return id, ok && len(body) == 1 && len(id) == 36 && uuid.Validate(id) == nil
}
