package config

import (
	"errors"
	"fmt"

	"device-utilization-review/internal/errcode"
)

// ErrorCode 配置层结构化错误码。
//
// 配置问题不 panic：服务起不来时运维要一眼看出「缺哪一项、去哪儿补」，
// 所以每个错误都带错误码 + 字段路径 + 一句可执行的说明。
//
// 码本身登记在统一错误码表里（internal/errcode）—— 配置层与接入层、
// 写回层共用一张表，同一个词在哪儿出现都是同一件事。
type ErrorCode = errcode.Code

const (
	// CodeFileNotFound 配置文件不存在或读不出来。
	CodeFileNotFound = errcode.CodeConfigFileNotFound
	// CodeInvalidYAML 配置文件不是合法 YAML。
	CodeInvalidYAML = errcode.CodeConfigInvalidYAML
	// CodeUnknownField 配置项名写错（YAML 里有本程序不认识的字段）。
	CodeUnknownField = errcode.CodeConfigUnknownField
	// CodeMissingField 必填配置项缺失。
	CodeMissingField = errcode.CodeConfigMissingField
	// CodeInvalidValue 配置项取值非法（超出区间或类型不对）。
	CodeInvalidValue = errcode.CodeConfigInvalidValue
	// CodePathNotFound 配置里声明的路径在磁盘上不存在。
	CodePathNotFound = errcode.CodeConfigPathNotFound
	// CodeMissingCredential 凭据环境变量未设置或为空。
	CodeMissingCredential = errcode.CodeConfigMissingCredential
)

// Error 结构化配置错误。
type Error struct {
	Code    ErrorCode // 错误码
	Field   string    // 出问题的配置项路径，如 ingest.asset_base_url
	Message string    // 一句可执行的说明
	Err     error     // 原始错误（可为 nil）
}

// Error 渲染成「错误码 [字段] 说明」，便于直接打进日志与 CLI 输出。
func (e *Error) Error() string {
	if e.Field != "" {
		return fmt.Sprintf("%s [%s] %s", e.Code, e.Field, e.Message)
	}
	return fmt.Sprintf("%s %s", e.Code, e.Message)
}

// Unwrap 保留原始错误，errors.Is / errors.As 仍能向下匹配。
func (e *Error) Unwrap() error { return e.Err }

// CodeOf 从任意错误里取出配置错误码；不是配置错误时返回空串。
func CodeOf(err error) string {
	var ce *Error
	if errors.As(err, &ce) {
		return string(ce.Code)
	}
	return ""
}
