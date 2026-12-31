package delivery

import (
	"context"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

// Batch describes the last batch offered by the broker and its total body bytes.
type Batch struct {
	Count int
	Bytes int
}

// Consume claims a broker batch and hands it to the conversation's save
// function. The broker retains the claim until that function succeeds.
func Consume(ctx context.Context, inbox messaging.Agent, options messaging.ReadOptions, save messaging.Handler) (Batch, error) {
	var batch Batch
	_, err := inbox.Consume(ctx, options, func(saveCtx context.Context, messages []messaging.Message) error {
		batch.Count = len(messages)
		if batch.Count == 0 {
			return nil
		}
		for _, message := range messages {
			batch.Bytes += len(message.Body)
		}
		return save(saveCtx, messages)
	})
	return batch, err
}
