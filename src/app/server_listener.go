package app

import (
	"net"
	"sync"
)

type ConnectionDispatcher struct {
	listener  net.Listener
	mu        sync.Mutex
	active    *DispatchListener
	done      chan struct{}
	once      sync.Once
	startOnce sync.Once
}

type DispatchListener struct {
	dispatcher  *ConnectionDispatcher
	connections chan net.Conn
	done        chan struct{}
	mu          sync.Mutex
	closed      bool
	once        sync.Once
}

func NewConnectionDispatcher(listener net.Listener) *ConnectionDispatcher {
	return &ConnectionDispatcher{listener: listener, done: make(chan struct{})}
}

func (dispatcher *ConnectionDispatcher) Replace() *DispatchListener {
	lease := &DispatchListener{dispatcher: dispatcher, connections: make(chan net.Conn, 128), done: make(chan struct{})}
	dispatcher.mu.Lock()
	previous := dispatcher.active
	dispatcher.active = lease
	dispatcher.mu.Unlock()
	dispatcher.startOnce.Do(func() { go dispatcher.acceptLoop() })
	if previous != nil {
		_ = previous.Close()
	}
	return lease
}

func (dispatcher *ConnectionDispatcher) acceptLoop() {
	for {
		connection, err := dispatcher.listener.Accept()
		if err != nil {
			select {
			case <-dispatcher.done:
				return
			default:
				continue
			}
		}
		dispatcher.mu.Lock()
		active := dispatcher.active
		dispatcher.mu.Unlock()
		if active == nil || !active.deliver(connection) {
			_ = connection.Close()
		}
	}
}

func (dispatcher *ConnectionDispatcher) Close() error {
	var err error
	dispatcher.once.Do(func() {
		close(dispatcher.done)
		dispatcher.mu.Lock()
		active := dispatcher.active
		dispatcher.active = nil
		dispatcher.mu.Unlock()
		if active != nil {
			_ = active.Close()
		}
		err = dispatcher.listener.Close()
	})
	return err
}

func (listener *DispatchListener) deliver(connection net.Conn) bool {
	listener.mu.Lock()
	defer listener.mu.Unlock()
	if listener.closed {
		return false
	}
	select {
	case listener.connections <- connection:
		return true
	default:
		return false
	}
}

func (listener *DispatchListener) Accept() (net.Conn, error) {
	select {
	case connection := <-listener.connections:
		if connection == nil {
			return nil, net.ErrClosed
		}
		return connection, nil
	case <-listener.done:
		return nil, net.ErrClosed
	}
}

func (listener *DispatchListener) Close() error {
	listener.once.Do(func() {
		listener.mu.Lock()
		listener.closed = true
		close(listener.done)
		for {
			select {
			case connection := <-listener.connections:
				if connection != nil {
					_ = connection.Close()
				}
			default:
				listener.mu.Unlock()
				return
			}
		}
	})
	return nil
}

func (listener *DispatchListener) Addr() net.Addr { return listener.dispatcher.listener.Addr() }

var _ net.Listener = (*DispatchListener)(nil)
