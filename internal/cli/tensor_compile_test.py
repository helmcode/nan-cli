import json
import pathlib
import subprocess
import sys
import unittest

SCRIPT = pathlib.Path(__file__).with_name("tensor_compile.py")


def run_compiler(source, raw=None):
    data = raw if raw is not None else source.encode("utf-8")
    return subprocess.run(
        [sys.executable, "-I", "-S", "-B", str(SCRIPT)],
        input=data,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        timeout=10,
    )


class CompilerTest(unittest.TestCase):
    def ok(self, source):
        proc = run_compiler(source)
        self.assertEqual(proc.returncode, 0, proc.stderr.decode("utf-8", "replace"))
        self.assertEqual(proc.stderr, b"")
        plan = json.loads(proc.stdout.decode("utf-8"))
        self.assertIsInstance(plan, list)
        self.assertGreaterEqual(len(plan), 1)
        self.assertLessEqual(len(plan), 64)
        self.assertLessEqual(len(proc.stdout), 262144)
        return plan

    def bad(self, source, raw=None):
        proc = run_compiler(source, raw=raw)
        self.assertNotEqual(proc.returncode, 0)
        self.assertEqual(proc.stdout, b"")
        err = proc.stderr.decode("utf-8")
        self.assertTrue(err.strip())
        self.assertLess(len(err), 160)
        self.assertNotIn("Traceback", err)
        return err

    def test_creations_and_unary(self):
        source = """\
import torch
a = torch.randn(2, 3)
b = torch.rand(4, 1)
c = torch.zeros(1, 2)
d = torch.ones(2, 2)
e = torch.relu(a)
f = torch.sigmoid(a)
g = torch.tanh(a)
h = torch.square(a)
i = torch.sum(a)
j = torch.mean(a)
k = torch.softmax(a, dim=-1)
l = a.relu().sigmoid().tanh().square().sum().mean()
m = a.sum()
n = a.mean()
o = a.square()
p = a.relu()
q = a.tanh()
r = a.sigmoid()
print(r)
"""
        plan = self.ok(source)
        self.assertEqual(plan[0], ["randn", 2, 3])
        self.assertEqual(plan[1], ["rand", 4, 1])
        self.assertEqual(plan[2], ["zeros", 1, 2])
        self.assertEqual(plan[3], ["ones", 2, 2])
        self.assertEqual(plan[4], ["relu", 0])
        self.assertEqual(plan[5], ["sigmoid", 0])
        self.assertEqual(plan[6], ["tanh", 0])
        self.assertEqual(plan[7], ["square", 0])
        self.assertEqual(plan[8], ["sum", 0])
        self.assertEqual(plan[9], ["mean", 0])
        self.assertEqual(plan[10], ["softmax", 0])
        self.assertEqual(plan[11], ["relu", 0])
        self.assertEqual(plan[12], ["sigmoid", 11])
        self.assertEqual(plan[13], ["tanh", 12])
        self.assertEqual(plan[14], ["square", 13])
        self.assertEqual(plan[15], ["sum", 14])
        self.assertEqual(plan[16], ["mean", 15])
        self.assertEqual(plan[17], ["sum", 0])
        self.assertEqual(plan[18], ["mean", 0])
        self.assertEqual(plan[19], ["square", 0])
        self.assertEqual(plan[20], ["relu", 0])
        self.assertEqual(plan[21], ["tanh", 0])
        self.assertEqual(plan[22], ["sigmoid", 0])
        self.assertEqual(plan[-1], ["sigmoid", 0])

    def test_tensor_literal_negative_and_float(self):
        plan = self.ok(
            'import torch\nprint(torch.tensor([[1, -2.5], [3, -4]]))\n'
        )
        self.assertEqual(plan, [["tensor", [[1, -2.5], [3, -4]]]])

    def test_binary_scale_shift_transpose_matmul(self):
        source = """\
import torch
a = torch.ones(2, 3)
b = torch.ones(2, 3)
c = a + b
d = a - b
e = a * b
f = a @ b.T
g = torch.matmul(a, b.T)
h = a * 2.5
i = -2 * a
j = a + 3
k = a - -4
l = a.T.T
m = a + a
print(l)
"""
        plan = self.ok(source)
        self.assertEqual(plan[0], ["ones", 2, 3])
        self.assertEqual(plan[1], ["ones", 2, 3])
        self.assertEqual(plan[2], ["add", 0, 1])
        self.assertEqual(plan[3], ["sub", 0, 1])
        self.assertEqual(plan[4], ["mul", 0, 1])
        self.assertEqual(plan[5], ["transpose", 1])
        self.assertEqual(plan[6], ["matmul", 0, 5])
        self.assertEqual(plan[7], ["transpose", 1])
        self.assertEqual(plan[8], ["matmul", 0, 7])
        self.assertEqual(plan[9], ["scale", 0, 2.5])
        self.assertEqual(plan[10], ["scale", 0, -2])
        self.assertEqual(plan[11], ["shift", 0, 3])
        self.assertEqual(plan[12], ["shift", 0, 4])
        self.assertEqual(plan[13], ["transpose", 0])
        self.assertEqual(plan[14], ["transpose", 13])
        self.assertEqual(plan[15], ["add", 0, 0])
        self.assertEqual(plan[-1], ["shift", 14, 0])

    def test_prints_existing_variable_after_later_assignment(self):
        source = """\
import torch
x = torch.ones(1, 2)
y = torch.zeros(2, 1)
print(x)
"""
        plan = self.ok(source)
        self.assertEqual(plan[:2], [["ones", 1, 2], ["zeros", 2, 1]])
        self.assertEqual(plan[-1], ["shift", 0, 0])

    def test_alias_assignment_adds_no_op(self):
        plan = self.ok(
            "import torch\na = torch.ones(2, 2)\nb = a\nprint(b)\n"
        )
        self.assertEqual(plan, [["ones", 2, 2]])

    def test_shape_errors(self):
        cases = [
            """import torch\nprint(torch.ones(2, 3) + torch.ones(3, 2))\n""",
            """import torch\nprint(torch.ones(2, 3) - torch.zeros(3, 2))\n""",
            """import torch\nprint(torch.ones(2, 3) @ torch.ones(2, 3))\n""",
            """import torch\nprint(torch.matmul(torch.ones(1, 2), torch.ones(3, 4)))\n""",
            """import torch\nprint(2 + torch.ones(1, 1))\n""",
            """import torch\nprint(torch.ones(1, 1) * torch.ones(1, 2))\n""",
        ]
        for source in cases:
            with self.subTest(source=source):
                self.bad(source)

    def test_grammar_and_syntax_rejections(self):
        cases = [
            "",
            "print(torch.ones(1, 1))",
            "import math\nprint(torch.ones(1, 1))",
            "import torch as t\nprint(t.ones(1, 1))",
            "from torch import ones\nprint(ones(1, 1))",
            "import torch\nimport torch\nprint(torch.ones(1, 1))",
            "import torch\nx, y = torch.ones(1, 1), torch.ones(1, 1)\nprint(x)",
            "import torch\nx = y = torch.ones(1, 1)\nprint(x)",
            "import torch\nx += torch.ones(1, 1)\nprint(x)",
            "import torch\nx: object = torch.ones(1, 1)\nprint(x)",
            "import torch\nif True:\n    x = torch.ones(1, 1)\nprint(x)",
            "import torch\nx = torch.ones(1, 1)\nprint(x)\nprint(x)",
            "import torch\nprint()",
            "import torch\nprint(torch.ones(1, 1), 2)",
            "import torch\nprint(torch.ones(1, 1), end='')",
            "import torch\nprint(missing)",
            "import torch\nprint(torch.ones(1, 1))\nx = torch.ones(1, 1)",
            "import torch\nprint(torch.ones(1, 1) / 2)",
            "import torch\nprint(torch.ones(1, 1) ** 2)",
            "import torch\nprint(torch.exp(torch.ones(1, 1)))",
            "import torch\nprint(torch.ones(1, 1).view(1, 1))",
            "import torch\nprint(torch.sum(torch.ones(1, 1), dim=1))",
            "import torch\nprint(torch.softmax(torch.ones(1, 1), dim=0))",
            "import torch\nprint(torch.softmax(torch.ones(1, 1), dim=1))",
            "import torch\nprint(torch.softmax(torch.ones(1, 1), -1))",
            "import torch\nprint(torch.softmax(torch.ones(1, 1)))",
            "import torch\nprint(-torch.ones(1, 1))",
            "import torch\ntorch = torch.ones(1, 1)\nprint(torch)",
            "import torch\nx = torch.ones(1, 1)\nprint((lambda: x)())",
        ]
        for source in cases:
            with self.subTest(source=source):
                self.bad(source)

    def test_value_and_literal_rejections(self):
        cases = [
            "import torch\nprint(torch.ones(2.0, 2))",
            "import torch\nprint(torch.ones(True, 2))",
            "import torch\nprint(torch.ones(0, 2))",
            "import torch\nprint(torch.ones(4097, 2))",
            "import torch\nprint(torch.ones(-1, 2))",
            "import torch\nprint(torch.tensor([]))",
            "import torch\nprint(torch.tensor([[1, 2], [3]]))",
            "import torch\nprint(torch.tensor([1, 2]))",
            "import torch\nprint(torch.tensor([[1, True]]))",
            "import torch\nprint(torch.tensor([[1 + 2]]))",
            "import torch\nprint(torch.tensor([[1000000001]]))",
            "import torch\nprint(torch.ones(1, 1) * 1e10)",
            "import torch\nprint(torch.ones(1, 1) * 1e309)",
            "import torch\nprint(torch.ones(1, 1) * float('nan'))",
            "import torch\nprint(torch.ones(1, 1) + True)",
        ]
        for source in cases:
            with self.subTest(source=source):
                self.bad(source)

    def test_resource_limits(self):
        lines = ["import torch", "a = torch.ones(1, 1)"]
        for index in range(64):
            lines.append(f"a = a + 1")
        lines.append("print(a)")
        self.bad("\n".join(lines) + "\n")

        self.bad("import torch\nprint(torch.ones(4096, 4096) + torch.ones(4096, 4096))\n")
        self.bad("import torch\nprint(torch.ones(65, 64))\n")
        self.assertEqual(self.ok("import torch\nprint(torch.ones(64, 64))\n"), [["ones", 64, 64]])

        self.bad(
            "import torch\nprint(torch.ones(1, 1))\n",
            raw=("import torch\n" + "#" * 65536 + "\nprint(torch.ones(1, 1))\n").encode(),
        )
        self.bad("", raw=b"\xff\xfe")

    def test_error_is_fixed_and_does_not_echo_source(self):
        err = self.bad("import torch\nSECRET_NAME = open('/etc/passwd')\nprint(SECRET_NAME)\n")
        self.assertNotIn("SECRET_NAME", err)
        self.assertNotIn("/etc/passwd", err)
        err = self.bad("import torch\nprint(torch.ones(2, 2) @ torch.ones(3, 3))\n")
        self.assertNotIn("torch", err)
        self.assertNotIn("ones", err)


if __name__ == "__main__":
    unittest.main()
