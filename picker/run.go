package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"sync/atomic"
	"syscall"
	"time"
)

// cmd is work done in the background. What it returns goes to the model's
// Update, as every key and every change of the terminal's size does.
type cmd func() any

// after returns a cmd that gives msg after d.
func after(d time.Duration, msg any) cmd {
	return func() any {
		time.Sleep(d)
		return msg
	}
}

type (
	sizeMsg      struct{ w, h int }
	resizedMsg   struct{} // the size has to be asked for
	terminateMsg struct{} // SIGTERM
	crashMsg     string   // a cmd panicked
)

// loop runs a model. Everything but the cmds happens in one goroutine, and
// while a session has the terminal that goroutine waits for it, so nothing
// else reads the keys typed for the session or writes over it.
type loop struct {
	term *terminal
	m    model
	msgs chan any
	away atomic.Bool // a session has the terminal
}

// run shows the picker until it is left. The terminal is then as it was
// before, also after an error or a panic.
func run(m model) (err error) {
	t, err := openTerminal(os.Stdin, os.Stdout)
	if err != nil {
		return err
	}
	l := &loop{term: t, m: m, msgs: make(chan any, 64)}
	defer func() {
		if r := recover(); r != nil {
			err = crash(r)
		}
		t.leave()
	}()

	// SIGINT is caught to do nothing: in the picker Ctrl+c is a key, and
	// pressed while ssh is still connecting it is meant for ssh only. Not
	// ignored, as ssh would then ignore it too.
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGWINCH)
	go l.forward(signals)

	if err := t.enter(false); err != nil {
		return err
	}
	l.resize()
	l.start(l.m.Init())
	return l.run()
}

func crash(r any) error { return fmt.Errorf("crashed: %v\n%s", r, debug.Stack()) }

func (l *loop) forward(signals <-chan os.Signal) {
	for s := range signals {
		switch {
		case l.away.Load():
			// the session ends in its own way, and the size is asked
			// for when it does
		case s == syscall.SIGTERM:
			l.send(terminateMsg{})
		case s == syscall.SIGWINCH:
			l.send(resizedMsg{})
		}
	}
}

// send hands a message to run, from any goroutine. Each has its own wake, so
// there is always one to take after a wait that was woken.
func (l *loop) send(msg any) {
	l.msgs <- msg
	l.term.wake()
}

func (l *loop) start(cmds []cmd) {
	for _, c := range cmds {
		go func() {
			defer func() {
				if r := recover(); r != nil {
					l.send(crashMsg(crash(r).Error()))
				}
			}()
			l.send(c())
		}()
	}
}

func (l *loop) update(msg any) {
	m, cmds := l.m.Update(msg)
	l.m = m
	l.start(cmds)
}

func (l *loop) resize() {
	w, h := l.term.size()
	l.update(sizeMsg{w, h})
}

func (l *loop) run() error {
	var keys decoder
	for !l.m.quit {
		if err := l.term.draw(l.m.View()); err != nil {
			return err
		}
		msg, err := l.next(&keys)
		if err != nil {
			return err
		}
		switch msg := msg.(type) {
		case crashMsg:
			return errors.New(string(msg))
		case terminateMsg:
			return nil
		case resizedMsg:
			l.resize()
		default:
			l.update(msg)
		}
		if l.m.opening != nil {
			keys = decoder{}
			if err := l.open(*l.m.opening); err != nil {
				return err
			}
		}
	}
	return nil
}

// next waits for the next message or key.
func (l *loop) next(keys *decoder) (any, error) {
	for {
		input, woken, err := l.term.wait(keys.timeout())
		if err != nil {
			return nil, err
		}
		if woken {
			// input waits, it is still there next time
			return <-l.msgs, nil
		}
		var msg any
		if input {
			b, err := l.term.readByte()
			if err != nil {
				return nil, err
			}
			msg = keys.feed(b)
		} else {
			msg = keys.expire()
		}
		if msg != nil {
			return msg, nil
		}
	}
}

// open gives the terminal to a session, until that ends or is detached from.
func (l *loop) open(t target) error {
	l.away.Store(true)
	l.term.leave()
	err := runSession(openCommand(t, l.m.config.dir(t), l.m.shell), t.String(), l.term.in, l.term.out)
	l.away.Store(false)
	if err := l.term.enter(true); err != nil {
		return err
	}
	l.resize()
	l.update(openedMsg{t, err})
	return nil
}
