"""Check PARITY.md against both SDKs. Standard library only; reads source, imports nothing.

    python tools/parity_check.py [--list | --write]

--write rewrites the feature matrix at the top of PARITY.md from the names tables below it.

Fails (exit 1) when:
- a name in the table does not exist in its SDK;
- a public Python name is in no row: the __all__ of zamp_sdk and of each zamp_sdk.<package>, and,
  where a package exports a module of its own (db exports datasets), that module's public
  functions and classes;
- an exported top-level Go identifier of a public package (go/, minus internal/ and conformance/)
  is in no row;
- a row's status does not match its cells ("both" needs names on both sides, "Python only: <reason>"
  none on the Go side, "Go only: <reason>" none on the Python side);
- the feature matrix is not what the names tables give.

It checks names, not what they take: a new keyword argument, a new method, or a name moved to the
wrong row passes. The shared cases in conformance/ are what hold behaviour together.

Python names are written without the zamp_sdk prefix: `Checkpoint` (root), `context.ChannelContext`,
`db.datasets.execute`. Go names are written as code writes them, `package.Name` (the module root is
`zamp`): `datasets.Execute`, `ztest.Pantheon.Close` (a method may be named too).
"""

import ast
import re
import sys
from pathlib import Path

ROOT = Path(__file__).absolute().parent.parent
PY = ROOT / "python" / "zamp_sdk"
GO = ROOT / "go"
TABLE = ROOT / "PARITY.md"
GO_SKIP = {"internal", "conformance"}


# --- Python ------------------------------------------------------------------------------------


def module_file(parts):
    """The source file of zamp_sdk.<parts>, or None."""
    path = PY.joinpath(*parts)
    if (path / "__init__.py").exists():
        return path / "__init__.py"
    if path.with_suffix(".py").exists():
        return path.with_suffix(".py")
    return None


def all_of(tree):
    """The module's __all__ as Python would have it: the last assignment, plus any += after it."""
    names = []
    for node in tree.body:
        if isinstance(node, ast.Assign) and any(
            getattr(t, "id", None) == "__all__" for t in node.targets
        ):
            names = list(ast.literal_eval(node.value))
        elif (
            isinstance(node, ast.AugAssign)
            and getattr(node.target, "id", None) == "__all__"
        ):
            names += list(ast.literal_eval(node.value))
    return names


def top_level_names(tree):
    names = set(all_of(tree))
    for node in tree.body:
        if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
            names.add(node.name)
        elif isinstance(node, ast.Assign):
            names.update(t.id for t in node.targets if isinstance(t, ast.Name))
        elif isinstance(node, (ast.Import, ast.ImportFrom)):
            names.update((a.asname or a.name).split(".")[0] for a in node.names)
    return names


def parse(path):
    return ast.parse(path.read_text(), filename=str(path))


def python_exists(name):
    parts = name.split(".")
    if module_file(parts) is not None:
        return True
    source = module_file(parts[:-1])
    return source is not None and parts[-1] in top_level_names(parse(source))


def module_public(tree):
    """A module's public names: its __all__, else the functions and classes it defines."""
    return all_of(tree) or [
        node.name
        for node in tree.body
        if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef))
        and not node.name.startswith("_")
    ]


def python_public():
    """{qualified name: root re-export source} for every name in a first-level __all__.

    A package that exports one of its own modules (db exports datasets) also exports what that
    module holds, so those names are public too.
    """
    public = {}
    root_tree = parse(PY / "__init__.py")
    origin = {}
    for node in root_tree.body:
        if (
            isinstance(node, ast.ImportFrom)
            and node.module
            and node.module.startswith("zamp_sdk")
        ):
            for a in node.names:
                origin[a.asname or a.name] = node.module
    for name in all_of(root_tree):
        public[name] = origin.get(name, "zamp_sdk")
    for package in sorted(p for p in PY.iterdir() if (p / "__init__.py").exists()):
        for name in all_of(parse(package / "__init__.py")):
            public[f"{package.name}.{name}"] = f"zamp_sdk.{package.name}"
            module = package / f"{name}.py"
            if module.exists():
                for inner in module_public(parse(module)):
                    public[f"{package.name}.{name}.{inner}"] = (
                        f"zamp_sdk.{package.name}"
                    )
    return public


def python_covered(name, source, listed):
    if name in listed:
        return True
    last = name.rsplit(".", 1)[-1]
    if "." not in name:
        # A root re-export is covered by a row naming it under any package.
        return any(n.rsplit(".", 1)[-1] == last for n in listed)
    package = name.split(".", 1)[0]
    # A package name is covered by a row naming its root re-export.
    return last in listed and python_public().get(last, "").startswith(
        f"zamp_sdk.{package}"
    )


# --- Go ----------------------------------------------------------------------------------------

DECL = re.compile(r"^(?:func|type|const|var) ([A-Z]\w*)", re.M)
BLOCK = re.compile(r"^(const|var|type) \(\n(.*?)^\)", re.M | re.S)
METHOD = r"^func \(\w+ \*?{type}(?:\[[^\]]*\])?\) {method}[\[(]"


def go_packages():
    """(package name, its source) for each public package; the name is its folder's last part."""
    seen = {}
    for path in sorted({p.parent for p in GO.rglob("*.go")}):
        rel = path.relative_to(GO)
        if rel.parts and rel.parts[0] in GO_SKIP:
            continue
        files = [f for f in path.glob("*.go") if not f.name.endswith("_test.go")]
        if files:
            name = rel.parts[-1] if rel.parts else "zamp"
            if name in seen:
                sys.exit(f"two public Go packages named {name}: {seen[name]} and {rel}")
            seen[name] = rel
            yield name, "\n".join(f.read_text() for f in files)


def go_exported(source):
    names = set(DECL.findall(source))
    for _, body in BLOCK.findall(source):
        for line in body.splitlines():
            m = re.match(r"^\t([A-Z]\w*(?:, *[A-Z]\w*)*)\b", line)
            if m:
                names.update(n.strip() for n in m.group(1).split(","))
    return names


def go_public():
    return {
        f"{pkg}.{name}" for pkg, source in go_packages() for name in go_exported(source)
    }


def go_exists(name, sources):
    pkg, _, rest = name.partition(".")
    source = sources.get(pkg)
    if source is None:
        return False
    if "." in rest:
        type_name, method = rest.split(".", 1)
        return (
            re.search(METHOD.format(type=type_name, method=method), source, re.M)
            is not None
        )
    return rest in go_exported(source)


# --- the table ---------------------------------------------------------------------------------

CELL_NAME = re.compile(r"`([^`]+)`")


def rows():
    """The rows of the names tables: line number, section, feature, Python names, Go names, status."""
    section = ""
    for number, line in enumerate(TABLE.read_text().splitlines(), 1):
        if line.startswith("### "):
            section = line[4:].strip()
        cells = [c.strip() for c in line.strip().strip("|").split("|")]
        if (
            not line.startswith("|")
            or len(cells) != 4
            or cells[0] in ("Feature", "")
            or set(cells[0]) <= {"-", " "}
        ):
            continue
        yield (
            number,
            section,
            cells[0],
            CELL_NAME.findall(cells[1]),
            CELL_NAME.findall(cells[2]),
            cells[3],
        )


# --- the matrix: the short view of the names tables --------------------------------------------

MATRIX_START, MATRIX_END = "<!-- matrix:start", "<!-- matrix:end -->"
NOT_YET = "Python only: no Go code needs it yet"


def marks(status):
    """A status as the matrix's Python and Go cells."""
    if status == "both":
        return "+", "+"
    if status == NOT_YET:
        return "+", "-"
    return ("+", "N/A") if status.startswith("Python only: ") else ("N/A", "+")


def matrix():
    """The matrix the names tables give: a table per section, a feature without its bracketed detail."""
    out, current = [], None
    for _, section, feature, _, _, status in rows():
        if section != current:
            current = section
            out += [
                "",
                f"### {section}",
                "",
                "| Feature | Python | Go |",
                "|---|:---:|:---:|",
            ]
        py, go = marks(status)
        out.append(f"| {feature.split(' (')[0]} | {py} | {go} |")
    return "\n".join(out[1:])


def matrix_in_file(text):
    """The file's text before the matrix (with its start line), the matrix, and the text from its end line on."""
    start = text.index(MATRIX_START)
    body = text.index("\n", start) + 1
    end = text.index(MATRIX_END)
    return text[:body], text[body:end].strip("\n"), text[end:]


def main():
    sources = dict(go_packages())
    py_public, go_names = python_public(), go_public()
    if "--list" in sys.argv:
        print("\n".join(["# python"] + sorted(py_public) + ["# go"] + sorted(go_names)))
        return 0
    if "--write" in sys.argv:
        head, _, tail = matrix_in_file(TABLE.read_text())
        TABLE.write_text(f"{head}\n{matrix()}\n\n{tail}")
        return 0
    problems, listed_py, listed_go = [], set(), set()
    count = 0
    if matrix_in_file(TABLE.read_text())[1] != matrix():
        problems.append(
            "PARITY.md: the feature matrix is not what the names tables give: run tools/parity_check.py --write"
        )
    for number, _, feature, py, go, status in rows():
        count += 1
        listed_py.update(py)
        listed_go.update(go)
        where = f"PARITY.md:{number} ({feature})"
        problems += [f"{where}: no Python name {n}" for n in py if not python_exists(n)]
        problems += [
            f"{where}: no Go name {n}" for n in go if not go_exists(n, sources)
        ]
        if status == "both":
            if not py or not go:
                problems.append(f"{where}: status 'both' needs names on both sides")
        elif status.startswith("Python only: "):
            if go or not py:
                problems.append(
                    f"{where}: 'Python only' takes Python names and no Go names"
                )
        elif status.startswith("Go only: "):
            if py or not go:
                problems.append(
                    f"{where}: 'Go only' takes Go names and no Python names"
                )
        else:
            problems.append(
                f"{where}: status must be 'both', 'Python only: <reason>' or 'Go only: <reason>'"
            )
    problems += [
        f"public Python name in no row: {n}"
        for n in sorted(py_public)
        if not python_covered(n, py_public[n], listed_py)
    ]
    problems += [
        f"exported Go name in no row: {n}" for n in sorted(go_names - listed_go)
    ]
    for p in problems:
        print(p)
    print(
        f"{count} rows; {len(py_public)} public Python names, {len(go_names)} exported Go names; {len(problems)} problems"
    )
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main())
