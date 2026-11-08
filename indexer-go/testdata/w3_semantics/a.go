package semantic

import (
	"example.com/semantic/dep"
	"fmt"
)

type Item struct{ Field int }
type Worker interface{ Run() int }
type Alias = Worker
type Box[T any] struct{ Value T }

const (
	Answer = 42
	Second = Answer
)

var Default = helper()
var X, Y = helper(), Answer

func helper() int         { return Answer }
func (Item) Run() int     { return helper() }
func (p *Item) Set(n int) { p.Field = n }
func (b Box[T]) Get() T   { return b.Value }
func (b *Box[T]) Set(v T) { b.Value = v }

func Use() int {
	var item Item
	item.Set(Default)
	var box Box[int]
	box.Set(dep.Value)
	fmt.Println(box.Get())
	Answer := 0
	return helper() + helper() + dep.Double(Second) + item.Run() + Answer
}

func init() { _ = helper() }
