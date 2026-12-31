//go:build !linux

package bridge

import (
	"context"
	"errors"

	"github.com/lyu-xg/terrace/internal/model"
)

var errNoBwrap = errors.New("bwrap sandbox requires Linux")

func (*RunOptions) probeBwrap(context.Context) error               { return errNoBwrap }
func (*connection) bwrapTurn(*localTurn, *model.TurnRequest) error { return errNoBwrap }
