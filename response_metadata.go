package main

import "agentgo/adapters"

// A reply carries statistics for the provider call that produced its accepted
// response (including a successful repair, if needed). Rate estimates use only
// project-configured prices, never invented prices or unknown token counts.
func (a *App) workModeResponseMetadata(project string, model ModelConfig, response adapters.Response) *adapters.ResponseMetadata {
	if response.Metadata == nil {
		return nil
	}
	result := *response.Metadata
	if !phase4IsOllama(model) && result.InputTokens != nil && result.OutputTokens != nil {
		if settings, err := a.loadPhase4Settings(project); err == nil {
			if rate, ok := settings.ModelRates[modelIDString(model.ID)]; ok && rate.InputUSDPerMillion > 0 && rate.OutputUSDPerMillion > 0 {
				cost := (float64(*result.InputTokens)*rate.InputUSDPerMillion + float64(*result.OutputTokens)*rate.OutputUSDPerMillion) / 1e6
				result.EstimatedCostUSD = &cost
			}
		}
	}
	return &result
}
func latestWorkModeReviewMetadata(messages []workModeReviewMessage) *adapters.ResponseMetadata {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Owner == workModeCallOwnerWorker {
			return messages[i].Metadata
		}
	}
	return nil
}
