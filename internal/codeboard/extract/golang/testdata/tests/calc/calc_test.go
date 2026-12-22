package calc

import (
	"fmt"
	"os"
	"testing"

	"example.com/calc/testify/suite"
)

func TestMain(m *testing.M) { os.Exit(m.Run()) }

func TestAdd(t *testing.T) {
	t.Run("zero", func(t *testing.T) { _ = Add(0, 0) })
}

func Test(t *testing.T) {}

func Test_underscore(t *testing.T) {}

func BenchmarkAdd(b *testing.B) {
	for b.Loop() {
		Add(1, 2)
	}
}

func FuzzAdd(f *testing.F) {}

func ExampleAdd() { fmt.Println(Add(1, 2)) }

func Testify(t *testing.T) {}

func TestWrongParam(x int) {}

func helper(t *testing.T) {}

type CalcSuite struct{ suite.Suite }

func (s *CalcSuite) TestSum() {}

func (s *CalcSuite) SetupTest() {}
