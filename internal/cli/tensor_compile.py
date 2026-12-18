"""Compile a tiny torch script into the managed tensor job JSON plan."""

import ast
import json
import math
import sys

MAX_INPUT_BYTES = 64 * 1024
MAX_PLAN_BYTES = 256 * 1024
MAX_INSTRUCTIONS = 64
MAX_DIMENSION = 4096
MAX_SCALAR = 1_000_000_000
MAX_TOTAL_ELEMENTS = 33_554_432
MAX_LAST_ELEMENTS = 4096

CREATION_OPS = {"randn", "rand", "zeros", "ones"}
UNARY_TORCH_OPS = {"relu", "sigmoid", "tanh", "sum", "mean", "square"}
UNARY_METHOD_OPS = {"sum", "mean", "square", "relu", "tanh", "sigmoid"}


class CompileError(Exception):
    def __init__(self, message, line=None):
        super().__init__(message)
        self.message = message
        self.line = line


def fail(message, line=None):
    raise CompileError(message, line)


def validate_scalar(value, line):
    if type(value) not in (int, float):
        fail("invalid numeric value", line)
    if isinstance(value, float) and not math.isfinite(value):
        fail("invalid numeric value", line)
    if abs(value) > MAX_SCALAR:
        fail("numeric value out of range", line)
    return value


def scalar_value(node):
    line = getattr(node, "lineno", None)
    if isinstance(node, ast.Constant):
        return validate_scalar(node.value, line)
    if isinstance(node, ast.UnaryOp) and isinstance(node.op, ast.USub):
        inner = node.operand
        if isinstance(inner, ast.Constant):
            value = -validate_scalar(inner.value, line)
            return validate_scalar(value, line)
    fail("invalid numeric value", line)


def is_scalar_candidate(node):
    return isinstance(node, ast.Constant) or (
        isinstance(node, ast.UnaryOp) and isinstance(node.op, ast.USub)
    )


def parse_dimension(node):
    line = getattr(node, "lineno", None)
    if isinstance(node, ast.Constant) and type(node.value) is int:
        value = node.value
        if 1 <= value <= MAX_DIMENSION:
            return value
    fail("invalid dimension", line)


class Compiler:
    def __init__(self):
        self.ops = []
        self.shapes = []
        self.total_elements = 0
        self.variables = {}

    def emit(self, op, shape, line):
        rows, cols = shape
        if not (1 <= rows <= MAX_DIMENSION and 1 <= cols <= MAX_DIMENSION):
            fail("invalid tensor shape", line)
        if len(self.ops) >= MAX_INSTRUCTIONS:
            fail("too many instructions", line)
        self.total_elements += rows * cols
        if self.total_elements > MAX_TOTAL_ELEMENTS:
            fail("too many tensor elements", line)
        self.ops.append(op)
        self.shapes.append(shape)
        return len(self.ops) - 1

    def shape_of(self, index):
        return self.shapes[index]

    def compile_literal(self, node, line):
        if not isinstance(node, ast.List) or not node.elts:
            fail("invalid tensor literal", line)
        rows = len(node.elts)
        if not 1 <= rows <= MAX_DIMENSION:
            fail("invalid tensor literal", line)
        values = []
        cols = None
        for row in node.elts:
            if not isinstance(row, ast.List) or not row.elts:
                fail("invalid tensor literal", line)
            if cols is None:
                cols = len(row.elts)
                if not 1 <= cols <= MAX_DIMENSION:
                    fail("invalid tensor literal", line)
            elif len(row.elts) != cols:
                fail("invalid tensor literal", line)
            values.append([scalar_value(item) for item in row.elts])
        return values, (rows, cols)

    def compile_unary(self, op, arg, line, collapse=False):
        index = self.compile_expr(arg)
        shape = (1, 1) if collapse else self.shape_of(index)
        return self.emit([op, index], shape, line)

    def compile_matmul(self, left, right, line):
        left_index = self.compile_expr(left)
        right_index = self.compile_expr(right)
        left_shape = self.shape_of(left_index)
        right_shape = self.shape_of(right_index)
        if left_shape[1] != right_shape[0]:
            fail("shape mismatch", line)
        return self.emit(
            ["matmul", left_index, right_index],
            (left_shape[0], right_shape[1]),
            line,
        )

    def compile_binary(self, node):
        line = node.lineno
        op_type = type(node.op)
        left = node.left
        right = node.right

        if op_type is ast.MatMult:
            return self.compile_matmul(left, right, line)

        if op_type is ast.Add:
            if is_scalar_candidate(right):
                scalar = scalar_value(right)
                index = self.compile_expr(left)
                return self.emit(["shift", index, scalar], self.shape_of(index), line)
            return self.compile_tensor_binary("add", left, right, line)

        if op_type is ast.Sub:
            if is_scalar_candidate(right):
                scalar = scalar_value(right)
                index = self.compile_expr(left)
                return self.emit(
                    ["shift", index, validate_scalar(-scalar, line)],
                    self.shape_of(index),
                    line,
                )
            return self.compile_tensor_binary("sub", left, right, line)

        if op_type is ast.Mult:
            if is_scalar_candidate(right):
                scalar = scalar_value(right)
                index = self.compile_expr(left)
                return self.emit(["scale", index, scalar], self.shape_of(index), line)
            if is_scalar_candidate(left):
                scalar = scalar_value(left)
                index = self.compile_expr(right)
                return self.emit(["scale", index, scalar], self.shape_of(index), line)
            return self.compile_tensor_binary("mul", left, right, line)

        fail("unsupported operator", line)

    def compile_tensor_binary(self, op, left, right, line):
        left_index = self.compile_expr(left)
        right_index = self.compile_expr(right)
        left_shape = self.shape_of(left_index)
        right_shape = self.shape_of(right_index)
        if left_shape != right_shape:
            fail("shape mismatch", line)
        return self.emit([op, left_index, right_index], left_shape, line)

    def compile_call(self, node):
        line = node.lineno
        func = node.func

        if isinstance(func, ast.Attribute):
            target = func.value
            attr = func.attr

            if isinstance(target, ast.Name) and target.id == "torch":
                if attr in CREATION_OPS:
                    if node.keywords or len(node.args) != 2:
                        fail("invalid call", line)
                    rows = parse_dimension(node.args[0])
                    cols = parse_dimension(node.args[1])
                    return self.emit([attr, rows, cols], (rows, cols), line)

                if attr == "tensor":
                    if node.keywords or len(node.args) != 1:
                        fail("invalid call", line)
                    values, shape = self.compile_literal(node.args[0], line)
                    return self.emit(["tensor", values], shape, line)

                if attr == "matmul":
                    if node.keywords or len(node.args) != 2:
                        fail("invalid call", line)
                    return self.compile_matmul(node.args[0], node.args[1], line)

                if attr in UNARY_TORCH_OPS:
                    if node.keywords or len(node.args) != 1:
                        fail("invalid call", line)
                    return self.compile_unary(
                        attr, node.args[0], line, collapse=attr in ("sum", "mean")
                    )

                if attr == "softmax":
                    if len(node.args) != 1 or len(node.keywords) != 1:
                        fail("invalid call", line)
                    keyword = node.keywords[0]
                    if keyword.arg != "dim":
                        fail("invalid call", line)
                    dim = scalar_value(keyword.value)
                    if type(dim) is not int or dim != -1:
                        fail("invalid softmax dimension", line)
                    return self.compile_unary("softmax", node.args[0], line)

                fail("unsupported function", line)

            if attr in UNARY_METHOD_OPS:
                if node.args or node.keywords:
                    fail("invalid call", line)
                return self.compile_unary(
                    attr, target, line, collapse=attr in ("sum", "mean")
                )

            fail("unsupported function", line)

        fail("unsupported function", line)

    def compile_attribute(self, node):
        line = node.lineno
        if node.attr == "T":
            index = self.compile_expr(node.value)
            rows, cols = self.shape_of(index)
            return self.emit(["transpose", index], (cols, rows), line)
        fail("unsupported attribute", line)

    def compile_expr(self, node):
        line = getattr(node, "lineno", None)

        if isinstance(node, ast.Name):
            if node.id in self.variables:
                return self.variables[node.id]
            fail("undefined variable", line)

        if isinstance(node, ast.Call):
            return self.compile_call(node)

        if isinstance(node, ast.Attribute):
            return self.compile_attribute(node)

        if isinstance(node, ast.BinOp):
            return self.compile_binary(node)

        fail("unsupported expression", line)

    def compile_script(self, module):
        body = module.body
        if len(body) < 2:
            fail("missing final print")

        first = body[0]
        if not (
            isinstance(first, ast.Import)
            and len(first.names) == 1
            and first.names[0].name == "torch"
            and first.names[0].asname is None
        ):
            fail("expected import torch", getattr(first, "lineno", None))

        last = body[-1]
        if not (
            isinstance(last, ast.Expr)
            and isinstance(last.value, ast.Call)
            and isinstance(last.value.func, ast.Name)
            and last.value.func.id == "print"
            and len(last.value.args) == 1
            and not last.value.keywords
        ):
            fail("expected final print", getattr(last, "lineno", None))

        for statement in body[1:-1]:
            line = getattr(statement, "lineno", None)
            if not isinstance(statement, ast.Assign):
                fail("unsupported statement", line)
            if len(statement.targets) != 1 or not isinstance(
                statement.targets[0], ast.Name
            ):
                fail("unsupported assignment", line)
            name = statement.targets[0].id
            if name in ("torch", "print"):
                fail("reserved variable name", line)
            index = self.compile_expr(statement.value)
            self.variables[name] = index

        print_line = last.lineno
        printed_index = self.compile_expr(last.value.args[0])
        if printed_index != len(self.ops) - 1:
            printed_index = self.emit(
                ["shift", printed_index, 0],
                self.shape_of(printed_index),
                print_line,
            )

        if not self.ops:
            fail("missing tensor result", print_line)
        if len(self.ops) > MAX_INSTRUCTIONS:
            fail("too many instructions", print_line)
        last_shape = self.shape_of(len(self.ops) - 1)
        if last_shape[0] * last_shape[1] > MAX_LAST_ELEMENTS:
            fail("last tensor is too large", print_line)
        return self.ops


def compile_source(source):
    try:
        module = ast.parse(source, mode="exec")
    except SyntaxError as exc:
        fail("invalid syntax", getattr(exc, "lineno", None))
    except (ValueError, TypeError):
        fail("invalid syntax")
    except (RecursionError, MemoryError):
        fail("invalid syntax")

    compiler = Compiler()
    ops = compiler.compile_script(module)
    text = json.dumps(ops, separators=(",", ":"), allow_nan=False)
    if len(text.encode("utf-8")) > MAX_PLAN_BYTES:
        fail("plan is too large")
    return text


def error_text(exc):
    if exc.line:
        return f"line {exc.line}: {exc.message}\n"
    return f"{exc.message}\n"


def main():
    try:
        data = sys.stdin.buffer.read(MAX_INPUT_BYTES + 1)
        if len(data) > MAX_INPUT_BYTES:
            fail("input exceeds 64 KiB")
        try:
            source = data.decode("utf-8")
        except UnicodeDecodeError:
            fail("input is not valid UTF-8")
        output = compile_source(source)
    except CompileError as exc:
        sys.stderr.write(error_text(exc))
        return 1
    except Exception:
        sys.stderr.write("compilation failed\n")
        return 1
    sys.stdout.write(output)
    return 0


if __name__ == "__main__":
    sys.exit(main())
