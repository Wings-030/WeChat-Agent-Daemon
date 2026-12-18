package pipeline

import (
	"sync"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/runtime"
)

// DebouncedItem captures one message within a coalesced sender window.
type DebouncedItem struct {
	ReceiptID   int64
	MessageID   string
	Text        string
	Quote       *channel.QuoteInfo
	Attachments []channel.MediaAttachment
	OccurredAt  time.Time
}

// DebouncedBatch represents sequential messages coalesced from one sender in one chat.
type DebouncedBatch struct {
	Channel    string
	ChatID     string
	SenderID   string
	SenderName string
	IsGroup    bool
	Profile    runtime.Profile
	Items      []DebouncedItem
}

type pendingBatch struct {
	batch DebouncedBatch
	timer *time.Timer
	onDue func(DebouncedBatch)
}

// Debouncer implements lightweight pure time-window coalescing per (channel, chat, sender).
type Debouncer struct {
	wg      sync.WaitGroup
	mu      sync.Mutex
	pending map[string]*pendingBatch
	closed  bool
}

// NewDebouncer constructs a Debouncer.
func NewDebouncer() *Debouncer {
	return &Debouncer{
		pending: make(map[string]*pendingBatch),
	}
}

func debounceKey(ch, chatID, senderID string) string {
	return ch + "\x00" + chatID + "\x00" + senderID
}

// Dispatch schedules an already assembled batch unless shutdown has begun.
func (d *Debouncer) Dispatch(batch DebouncedBatch, onDue func(DebouncedBatch)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		onDue(batch)
	}()
}

// Add appends item to the sender's pending batch and resets the debounce timer.
// When window <= 0, onDue is invoked immediately on a new goroutine.
func (d *Debouncer) Add(meta DebouncedBatch, item DebouncedItem, window time.Duration, onDue func(DebouncedBatch)) {
	if window <= 0 {
		meta.Items = []DebouncedItem{item}
		d.Dispatch(meta, onDue)
		return
	}
	key := debounceKey(meta.Channel, meta.ChatID, meta.SenderID)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}

	if pb, ok := d.pending[key]; ok {
		if item.ReceiptID != 0 {
			for _, existing := range pb.batch.Items {
				if existing.ReceiptID == item.ReceiptID {
					return
				}
			}
		}
		pb.batch.Items = append(pb.batch.Items, item)
		if pb.batch.SenderName == "" && meta.SenderName != "" {
			pb.batch.SenderName = meta.SenderName
		}
		pb.timer.Reset(window)
		return
	}

	meta.Items = []DebouncedItem{item}
	pb := &pendingBatch{
		batch: meta,
		onDue: onDue,
	}
	pb.timer = time.AfterFunc(window, func() {
		d.flushKey(key, pb)
	})
	d.pending[key] = pb
}

func (d *Debouncer) flushKey(key string, expected *pendingBatch) {
	d.mu.Lock()
	cur, ok := d.pending[key]
	if !ok || cur != expected || d.closed {
		d.mu.Unlock()
		return
	}
	delete(d.pending, key)
	batch := cur.batch
	cb := cur.onDue
	d.wg.Add(1)
	d.mu.Unlock()
	defer d.wg.Done()

	if len(batch.Items) > 0 && cb != nil {
		cb(batch)
	}
}

// Recall removes a recalled message from any pending debounce batch for the chat.
func (d *Debouncer) Recall(ch, chatID, messageID string) bool {
	if messageID == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	removed := false
	for key, pb := range d.pending {
		if pb.batch.Channel != ch || pb.batch.ChatID != chatID {
			continue
		}
		kept := pb.batch.Items[:0]
		for _, it := range pb.batch.Items {
			if it.MessageID == messageID {
				removed = true
				continue
			}
			kept = append(kept, it)
		}
		pb.batch.Items = kept
		if len(kept) == 0 {
			pb.timer.Stop()
			delete(d.pending, key)
		}
	}
	return removed
}

// Close cancels all pending debounce timers cleanly.
func (d *Debouncer) Close() {
	d.mu.Lock()
	d.closed = true
	for k, pb := range d.pending {
		pb.timer.Stop()
		delete(d.pending, k)
	}
	d.mu.Unlock()
	d.wg.Wait()
}
