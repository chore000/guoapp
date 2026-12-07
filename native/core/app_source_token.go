package core

import (
	"errors"
	"strings"
)

func (e *nativeEngine) sourceToken(input nativeInput) (any, error) {
	source := canonicalProviderSource(input.Source)
	if source != sourceTaoguo {
		return nil, errors.New("该站源不支持令牌配置")
	}
	switch strings.TrimSpace(input.Command) {
	case "", "status":
		return e.downloader.taoguoTokenStatus(), nil
	case "save":
		return e.downloader.saveTaoguoTokenText(input.Token)
	case "clear":
		return e.downloader.clearTaoguoToken()
	}
	return nil, errors.New("不支持的令牌操作")
}
