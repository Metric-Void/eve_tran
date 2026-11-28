package config

import (
	"fmt"
	"math"
)

func (c LLM) validateSampling() error {
	maxTemperature := 2.0
	if c.Driver == "anthropic" {
		maxTemperature = 1
	}
	for _, value := range []struct {
		name  string
		value *float64
		max   float64
	}{
		{"temperature", c.Temperature, maxTemperature},
		{"top_p", c.TopP, 1},
	} {
		if value.value != nil && (math.IsNaN(*value.value) || math.IsInf(*value.value, 0) ||
			*value.value < 0 || *value.value > value.max) {
			return fmt.Errorf("llm.%s must be between 0 and %g", value.name, value.max)
		}
	}
	if c.TopK != nil && *c.TopK < 0 {
		return fmt.Errorf("llm.top_k must be nonnegative")
	}
	for _, field := range []struct {
		name       string
		configured bool
	}{
		{"temperature", c.Temperature != nil}, {"top_p", c.TopP != nil}, {"top_k", c.TopK != nil},
	} {
		if _, exists := c.ExtraBody[field.name]; exists && field.configured {
			return fmt.Errorf("llm.%s conflicts with llm.extra_body.%s; configure it in only one place", field.name, field.name)
		}
	}
	return nil
}
