package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/aiusage"
)

func TestCheckRequiredModelPrices(t *testing.T) {
	prices, err := aiusage.ParsePrices("deepseek/deepseek-v4.1-flash=1,0.02,2")
	if err != nil {
		t.Fatal(err)
	}

	// 主模型已配价：通过
	if err := checkRequiredModelPrices(func(k string) string {
		if k == "AI_MODEL" {
			return "deepseek/deepseek-v4.1-flash"
		}
		return ""
	}, prices); err != nil {
		t.Fatalf("expected main model priced to pass, got: %v", err)
	}

	// 主模型未配价：失败并提示「费用上限没有生效」
	err = checkRequiredModelPrices(func(k string) string {
		if k == "AI_MODEL" {
			return "unpriced-model"
		}
		return ""
	}, prices)
	if err == nil || !strings.Contains(err.Error(), "费用上限没有生效") || !strings.Contains(err.Error(), "unpriced-model") {
		t.Fatalf("expected missing main model price error, got: %v", err)
	}

	// 分类器或 judge 覆盖模型未配价：失败并列出模型名
	err = checkRequiredModelPrices(func(k string) string {
		switch k {
		case "AI_MODEL":
			return "deepseek/deepseek-v4.1-flash"
		case "AI_CLASSIFIER_MODEL":
			return "unpriced-classifier"
		case "AI_ONLINE_EVAL_JUDGE_MODEL":
			return "unpriced-judge"
		}
		return ""
	}, prices)
	if err == nil || !strings.Contains(err.Error(), "费用上限没有生效") || !strings.Contains(err.Error(), "unpriced-classifier") || !strings.Contains(err.Error(), "unpriced-judge") {
		t.Fatalf("expected missing override model price error, got: %v", err)
	}

	// runCheck 集成校验：AI_API_KEY 开启但缺少 AI_MODEL_PRICES 时必须 FAIL
	var buf bytes.Buffer
	env := func(k string) string {
		switch k {
		case "AI_API_KEY":
			return "sk-live-real-random-key-1234567890abcdef"
		case "AI_MODEL":
			return "deepseek/deepseek-v4.1-flash"
		case "JWT_SECRET":
			return "jwt-secret-with-plenty-of-entropy-0123456789abcdef"
		}
		return ""
	}
	err = runCheck(t.Context(), env, &buf)
	if err == nil {
		t.Fatal("expected runCheck to fail when AI_MODEL_PRICES is missing")
	}
	if !strings.Contains(buf.String(), "费用上限没有生效") {
		t.Fatalf("expected check output to mention 费用上限没有生效, got:\n%s", buf.String())
	}
}
