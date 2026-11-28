package dropby

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"slices"

	"drop_by/internal/dropby/model"
)

type modelCandidate struct {
	modelSettings `yaml:",inline"`
	Probability   *float64 `yaml:"probability"`
	key           string
}

// 未填写与显式 0 含义不同。概率只管首选，名单顺序始终保留作兜底。
func resolveProbabilities(pool []modelCandidate) error {
	total, specified, missing := 0.0, 0, 0
	for i := range pool {
		item := &pool[i]
		// 断点只保存候选身份。顺序、概率、密钥变化不会把同一行动指向另一项原生配置。
		item.key = fmt.Sprintf("%x", sha256.Sum256([]byte(asJSON(item.modelSettings))))
		if item.Probability == nil {
			missing = i
			continue
		}
		p := *item.Probability
		if math.IsNaN(p) || p < 0 || p > 100 {
			return fmt.Errorf("probability 必须在 0 到 100 之间")
		}
		specified++
		total += p
	}
	if specified == 0 {
		return nil
	}
	if len(pool) == 2 && specified == 1 {
		rest := 100 - total
		pool[missing].Probability = &rest
		return nil
	}
	if specified != len(pool) || math.Abs(total-100) > 1e-10 {
		return fmt.Errorf("启用概率时请填齐 probability，合计 100（两项可省略一项）")
	}
	return nil
}

type replyPoolKey struct{}

// 每个行动独占一个顺序。首项即当前使用的模型；切换后从断点中一并移除已失败的项。
type replyPool struct {
	scene     modelScene
	remaining []modelCandidate
	save      func([]string) error
}

func (p *replyPool) keys() []string {
	keys := make([]string, len(p.remaining))
	for i, item := range p.remaining {
		keys[i] = item.key
	}
	return keys
}

func (cfg modelConfig) replyPool(scene modelScene, weighted bool, saved []string, draw func() float64) *replyPool {
	pool := cfg.pools[scene]
	if len(pool) == 0 {
		return nil
	}
	p := &replyPool{scene: scene}
	if len(saved) > 0 {
		// 配置可能重排。按身份找回当时尚可用的顺序；若全部被替换，用新名单的稳定顺序恢复。
		unused := slices.Clone(pool)
		for _, key := range saved {
			for i, item := range unused {
				if item.key == key {
					p.remaining = append(p.remaining, item)
					unused = slices.Delete(unused, i, i+1)
					break
				}
			}
		}
		if len(p.remaining) > 0 {
			return p
		}
		weighted = false
	}
	first := 0
	if weighted && pool[0].Probability != nil {
		point := draw() * 100
		for i, item := range pool {
			if *item.Probability == 0 {
				continue
			}
			first = i
			point -= *item.Probability
			if point < 0 {
				break
			}
		}
	}
	p.remaining = append(p.remaining, pool[first])
	p.remaining = append(p.remaining, pool[:first]...)
	p.remaining = append(p.remaining, pool[first+1:]...)
	return p
}

func (cfg modelConfig) poolForCall(ctx context.Context) *replyPool {
	scene := sceneFromContext(ctx)
	if p, _ := ctx.Value(replyPoolKey{}).(*replyPool); p != nil && p.scene == scene {
		return p
	}
	// 独立设置等单次调用按名单顺序开始。嵌套的其他场景也使用自己的配置。
	return cfg.replyPool(scene, false, nil, nil)
}

// 只有调用边界确认未执行且属于接入点故障，才给外层换模型的依据。
// 有用量回执、共享预算/存储错误、取消及输入问题都不靠换供应商补发。
type switchableModelError struct{ error }

func (e *switchableModelError) Unwrap() error { return e.error }

func classifyRouteFailure(err error, result modelResult) error {
	var failure *requestFailure
	var accounting *modelAccountingError
	if err != nil && !result.HasUsage && result.CostError == nil && !errors.As(err, &accounting) &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, model.ErrInputTooLarge) &&
		errors.As(err, &failure) && (failure.Free || (failure.NotSent && failure.Temporary)) {
		return &switchableModelError{err}
	}
	return err
}
