//go:build !windows && !darwin

package clipimage

import (
	"fmt"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

func writePNGBytes(_ []byte) error {
	return fmt.Errorf("%w：当前平台暂未实现剪贴板写图", ports.ErrUnsupported)
}
