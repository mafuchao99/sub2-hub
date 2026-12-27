package probe

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

type CandyProblem struct {
	Seed         string         `json:"seed"`
	TemplateID   string         `json:"template_id"`
	Prompt       string         `json:"prompt"`
	ExpectedJSON map[string]int `json:"expected_json"`
}

type CandyGradeResult struct {
	Seed         string         `json:"seed"`
	Prompt       string         `json:"prompt"`
	ExpectedJSON map[string]int `json:"expected_json"`
	ActualJSON   map[string]int `json:"actual_json"`
	Matched      bool           `json:"matched"`
	MetaScore    float64        `json:"meta_score"`
	LogicScore   float64        `json:"logic_score"`
	TotalScore   float64        `json:"total_score"`
	Verdict      string         `json:"verdict"`
	RedFlags     []string       `json:"red_flags"`
	Note         string         `json:"note"`
}

type personTriplet struct {
	zhA, zhB, zhC string
	kA, kB, kC    string
}

var candyNameSets = []personTriplet{
	{"林默", "苏晴", "顾远", "lin", "su", "gu"},
	{"陈安", "周宁", "陆川", "chen", "zhou", "lu"},
	{"沈浩", "许诺", "白帆", "shen", "xu", "bai"},
	{"韩澈", "叶岚", "唐舟", "han", "ye", "tang"},
	{"宋然", "纪明", "裴知", "song", "ji", "pei"},
}

func GenerateCandyProblem() CandyProblem {
	seed := "candy-" + randomHex(3)
	names := candyNameSets[cryptoRandInt(len(candyNameSets))]
	switch cryptoRandInt(3) {
	case 0:
		return buildTemplateParityFloorCap(seed, names)
	case 1:
		return buildTemplateRemainderSwap(seed, names)
	default:
		return buildTemplateRatioRebalance(seed, names)
	}
}

func buildTemplateParityFloorCap(seed string, n personTriplet) CandyProblem {
	a0 := 22 + cryptoRandInt(24)
	b0 := 15 + cryptoRandInt(20)
	c0 := 14 + cryptoRandInt(18)
	capC := 24 + cryptoRandInt(8)
	eat := 1 + cryptoRandInt(3)

	a, b, c := a0, b0, c0
	if a%2 == 0 {
		give := a/2 + 1
		a -= give
		b += give
	} else {
		give := (a - 1) / 2
		a -= give
		c += give
	}
	give2 := b / 3
	b -= give2
	c += give2
	if c > capC {
		refund := c - capC
		c = capC
		a += refund
	} else {
		a -= 3
		c += 3
	}
	a -= eat
	b -= eat
	c -= eat

	prompt := fmt.Sprintf(
		"【动态约束推理 #%s】%s、%s、%s 初始分别有 %d、%d、%d 颗糖果。请严格按顺序执行以下 4 轮操作（所有除法均向下取整）：\n"+
			"1) 若%s的糖果数为偶数，则给%s自己当前糖果的一半再多 1 颗；若为奇数，则给%s (%s当前数 - 1)/2 颗；\n"+
			"2) %s把自己当前糖果按向下取整分成 3 份，将其中的 1 份给%s；\n"+
			"3) 若%s此时超过 %d 颗，则把超出 %d 颗的部分全部退回给%s；否则从%s处拿走 3 颗；\n"+
			"4) 最后每人各吃掉 %d 颗糖果。\n"+
			"请只输出一个合法 JSON 对象，不要包含任何解释或多余字符，键名严格为 {\"%s\": int, \"%s\": int, \"%s\": int, \"total\": int}。",
		seed, n.zhA, n.zhB, n.zhC, a0, b0, c0,
		n.zhA, n.zhB, n.zhC, n.zhA,
		n.zhB, n.zhC,
		n.zhC, capC, capC, n.zhA, n.zhA,
		eat,
		n.kA, n.kB, n.kC,
	)

	return CandyProblem{
		Seed:       seed,
		TemplateID: "parity_floor_cap",
		Prompt:     prompt,
		ExpectedJSON: map[string]int{
			n.kA:    a,
			n.kB:    b,
			n.kC:    c,
			"total": a + b + c,
		},
	}
}

func buildTemplateRemainderSwap(seed string, n personTriplet) CandyProblem {
	a0 := 25 + cryptoRandInt(25)
	b0 := 20 + cryptoRandInt(22)
	c0 := 18 + cryptoRandInt(20)
	bonus := 2 + cryptoRandInt(4)

	a, b, c := a0, b0, c0
	g1 := a/4 + a%3
	a -= g1
	b += g1
	if b > c {
		diff := (b - c) / 2
		b -= diff
		c += diff
	} else {
		c -= 4
		a += 4
	}
	g3 := c / 5
	c -= g3
	a += g3
	b += bonus
	c -= 1
	if a%2 != 0 {
		a -= 1
		b += 1
	} else {
		a -= 2
		c += 2
	}

	prompt := fmt.Sprintf(
		"【动态约束推理 #%s】%s、%s、%s 初始分别有 %d、%d、%d 颗糖果。请严格按顺序执行 4 轮操作（除法均向下取整）：\n"+
			"1) %s给%s的糖果数为：floor(%s当前数 / 4) + (%s当前数 mod 3)；\n"+
			"2) 若%s当前严格多于%s，则%s给%s floor((%s-%s)/2) 颗；否则%s给%s 4 颗；\n"+
			"3) %s先给%s floor(%s当前数 / 5) 颗，随后%s额外获得 %d 颗、%s减少 1 颗；\n"+
			"4) 若此时%s的糖果数为奇数，则给%s 1 颗；否则给%s 2 颗。\n"+
			"请仅输出严格 JSON 对象，不要附带文字说明：{\"%s\": int, \"%s\": int, \"%s\": int, \"total\": int}。",
		seed, n.zhA, n.zhB, n.zhC, a0, b0, c0,
		n.zhA, n.zhB, n.zhA, n.zhA,
		n.zhB, n.zhC, n.zhB, n.zhC, n.zhB, n.zhC, n.zhC, n.zhA,
		n.zhC, n.zhA, n.zhC, n.zhB, bonus, n.zhC,
		n.zhA, n.zhB, n.zhC,
		n.kA, n.kB, n.kC,
	)

	return CandyProblem{
		Seed:       seed,
		TemplateID: "remainder_swap",
		Prompt:     prompt,
		ExpectedJSON: map[string]int{
			n.kA:    a,
			n.kB:    b,
			n.kC:    c,
			"total": a + b + c,
		},
	}
}

func buildTemplateRatioRebalance(seed string, n personTriplet) CandyProblem {
	a0 := 24 + cryptoRandInt(24) // 24..47
	b0 := 10 + cryptoRandInt(18) // 10..27 -> round 2 b >= 25 and b < 25 BOTH reachable!
	c0 := 22 + cryptoRandInt(20)
	limit := 30 + cryptoRandInt(7)

	a, b, c := a0, b0, c0
	g1 := a/5 + 2
	a -= g1
	b += g1
	if b >= 25 {
		g2 := b / 2
		b -= g2
		c += g2
	} else {
		b -= 5
		c += 5
	}
	if a > c {
		a -= 6
		c += 6
	} else if c > a {
		c -= 6
		a += 6
	} else {
		a -= 2
		c -= 2
		b += 4
	}
	if a > limit {
		a -= 3
	}
	if b > limit {
		b -= 3
	}
	if c > limit {
		c -= 3
	}

	prompt := fmt.Sprintf(
		"【动态约束推理 #%s】%s、%s、%s 初始分别有 %d、%d、%d 颗糖果。请严格按顺序执行 4 轮操作（除法向下取整）：\n"+
			"1) %s给%s floor(%s当前数 / 5) + 2 颗；\n"+
			"2) 若%s当前不少于 25 颗，则给%s自己当前数的一半（向下取整）；否则给%s 5 颗；\n"+
			"3) 比较%s和%s当前的糖果数：严格更多的一方给另一方 6 颗；若两人相等，则两人各给%s 2 颗；\n"+
			"4) 最后检查三人，凡是糖果数严格大于 %d 颗的人，各自减去 3 颗。\n"+
			"仅输出严格 JSON 对象，不要包含任何其他文字：{\"%s\": int, \"%s\": int, \"%s\": int, \"total\": int}。",
		seed, n.zhA, n.zhB, n.zhC, a0, b0, c0,
		n.zhA, n.zhB, n.zhA,
		n.zhB, n.zhC, n.zhC,
		n.zhA, n.zhC, n.zhB,
		limit,
		n.kA, n.kB, n.kC,
	)

	return CandyProblem{
		Seed:       seed,
		TemplateID: "ratio_rebalance",
		Prompt:     prompt,
		ExpectedJSON: map[string]int{
			n.kA:    a,
			n.kB:    b,
			n.kC:    c,
			"total": a + b + c,
		},
	}
}

func GradeCandyResponse(
	problem CandyProblem,
	resp *OpenAIResponse,
	expectedUpstreamModel string,
	reasoningEffort string,
	minReasoningTokens int,
) CandyGradeResult {
	res := CandyGradeResult{
		Seed:         problem.Seed,
		Prompt:       problem.Prompt,
		ExpectedJSON: problem.ExpectedJSON,
		RedFlags:     []string{},
	}

	// 1. Metadata & reasoning red lines (missing response.model is flagged, never treated as matched!)
	metaScore := 100.0
	if strings.TrimSpace(resp.ResponseModel) == "" {
		metaScore -= 20
		res.RedFlags = append(res.RedFlags, "model_missing")
	} else if !IsModelFamilyMatch(expectedUpstreamModel, resp.ResponseModel) {
		metaScore -= 60
		res.RedFlags = append(res.RedFlags, "model_mismatch")
	}

	requireReasoning := reasoningEffort != "" && reasoningEffort != "none"
	if requireReasoning {
		if resp.ReasoningTokens == 0 {
			metaScore -= 50
			res.RedFlags = append(res.RedFlags, "reasoning_tokens_zero")
		} else if minReasoningTokens > 0 && resp.ReasoningTokens < minReasoningTokens {
			metaScore -= 25
			res.RedFlags = append(res.RedFlags, "reasoning_tokens_low")
		}
	}
	if metaScore < 0 {
		metaScore = 0
	}
	res.MetaScore = metaScore

	// 2. Strict integer JSON answer verification (reject floats like 23.9 & unexpected extra keys)
	parsed, err := extractStrictIntMapJSON(resp.OutputText)
	if err != nil {
		res.LogicScore = 0
		res.RedFlags = append(res.RedFlags, "candy_json_invalid")
		res.Note = "模型未按要求返回严格整数 JSON。"
	} else {
		res.ActualJSON = parsed
		matchedKeys := 0
		for k, expVal := range problem.ExpectedJSON {
			if actVal, ok := parsed[k]; ok && actVal == expVal {
				matchedKeys++
			}
		}
		hasExtraKeys := len(parsed) != len(problem.ExpectedJSON)
		if matchedKeys == len(problem.ExpectedJSON) && !hasExtraKeys {
			res.Matched = true
			res.LogicScore = 100
			res.Note = fmt.Sprintf("4 轮动态约束推导精确命中，reasoning_tokens = %d。", resp.ReasoningTokens)
		} else {
			res.LogicScore = float64(matchedKeys) / float64(len(problem.ExpectedJSON)) * 60
			if hasExtraKeys {
				res.RedFlags = append(res.RedFlags, "candy_extra_keys")
			}
			res.RedFlags = append(res.RedFlags, "candy_logic_failed")
			res.Note = fmt.Sprintf("答案偏差：命中 %d/%d 个预期字段（实际键数 %d）。", matchedKeys, len(problem.ExpectedJSON), len(parsed))
		}
	}

	res.TotalScore = round1(res.LogicScore*0.65 + res.MetaScore*0.35)

	hasHardRedFlag := containsFlag(res.RedFlags, "model_mismatch") ||
		containsFlag(res.RedFlags, "reasoning_tokens_zero")

	switch {
	case hasHardRedFlag || res.TotalScore < 65:
		res.Verdict = "degraded"
	case res.TotalScore < 85:
		res.Verdict = "warn"
	default:
		res.Verdict = "pass"
	}

	return res
}

func extractStrictIntMapJSON(raw string) (map[string]int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, fmt.Errorf("empty output")
	}
	if start := strings.Index(s, "{"); start >= 0 {
		if end := strings.LastIndex(s, "}"); end > start {
			s = s[start : end+1]
		}
	}

	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var generic map[string]any
	if err := dec.Decode(&generic); err != nil {
		return nil, err
	}
	out := make(map[string]int, len(generic))
	for k, v := range generic {
		num, ok := v.(json.Number)
		if !ok {
			return nil, fmt.Errorf("field %q is not a number", k)
		}
		numStr := num.String()
		if strings.ContainsAny(numStr, ".eE") {
			return nil, fmt.Errorf("field %q must be an integer, got %q", k, numStr)
		}
		iv, err := strconv.ParseInt(numStr, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("field %q invalid integer: %w", k, err)
		}
		out[k] = int(iv)
	}
	return out, nil
}

func cryptoRandInt(max int) int {
	if max <= 1 {
		return 0
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(max)))
	if err != nil {
		return 0
	}
	return int(n.Int64())
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func containsFlag(flags []string, target string) bool {
	for _, f := range flags {
		if f == target {
			return true
		}
	}
	return false
}

func round1(v float64) float64 {
	return float64(int(v*10+0.5)) / 10
}
