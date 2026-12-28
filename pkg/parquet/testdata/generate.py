"""Writes the fixtures of the parquet and snappy packages' tests, with pyarrow and DuckDB.

The tests work out what every row holds from its number, as this does, so the two must be changed together.

    python -m venv venv && venv/bin/pip install pyarrow duckdb
    venv/bin/python pkg/parquet/testdata/generate.py
"""

import datetime
import decimal
import pathlib

import duckdb
import pyarrow
import pyarrow.parquet

ROWS = 2000
SMALL = 60
HERE = pathlib.Path(__file__).parent
SNAPPY = HERE.parent.parent / "snappy" / "testdata"


def nothing_at(every, row):
    return row % every == 0


def table(rows=ROWS):
    numbers = range(rows)
    epoch = datetime.datetime(1970, 1, 1)
    columns = {
        "id": pyarrow.array(list(numbers), pyarrow.int64()),
        "flag": pyarrow.array([None if nothing_at(7, n) else n % 3 == 0 for n in numbers], pyarrow.bool_()),
        "small": pyarrow.array([None if nothing_at(11, n) else n % 100 - 50 for n in numbers], pyarrow.int32()),
        "big": pyarrow.array([n * 1_000_003 for n in numbers], pyarrow.int64()),
        "ratio": pyarrow.array([n / 4 for n in numbers], pyarrow.float32()),
        "value": pyarrow.array([None if nothing_at(5, n) else n * 0.5 for n in numbers], pyarrow.float64()),
        "name": pyarrow.array([f"row-{n}" for n in numbers], pyarrow.string()),
        "kind": pyarrow.array([None if nothing_at(13, n) else f"kind-{n % 5}" for n in numbers], pyarrow.string()),
        "text": pyarrow.array(["" if n % 2 == 0 else "x" * (n % 40) for n in numbers], pyarrow.string()),
        "data": pyarrow.array([bytes([n % 256, n // 256 % 256]) for n in numbers], pyarrow.binary()),
        "fixed": pyarrow.array([None if nothing_at(9, n) else n.to_bytes(4, "big") for n in numbers], pyarrow.binary(4)),
        "stamp": pyarrow.array([epoch + datetime.timedelta(seconds=n) for n in numbers], pyarrow.timestamp("us", tz="UTC")),
        "day": pyarrow.array([datetime.date(1970, 1, 1) + datetime.timedelta(days=n) for n in numbers], pyarrow.date32()),
        "amount": pyarrow.array([decimal.Decimal(n) / 100 for n in numbers], pyarrow.decimal128(9, 2)),
        "nothing": pyarrow.array([None] * rows, pyarrow.string()),
    }
    schema = pyarrow.schema(
        [pyarrow.field(name, array.type, nullable=name not in ("id", "name")) for name, array in columns.items()]
    )
    return pyarrow.Table.from_arrays(list(columns.values()), schema=schema)


def write(name, data=None, **options):
    options.setdefault("row_group_size", 700)
    options.setdefault("data_page_version", "1.0")
    options.setdefault("write_statistics", False)
    pyarrow.parquet.write_table(table() if data is None else data, HERE / name, **options)


# Dictionaries, several pages to a column, and a dictionary too small for "name", which falls back to plain.
# Pages are measured between batches, so small pages take small batches.
write("arrow_snappy.parquet", compression="snappy", data_page_size=1024, dictionary_pagesize_limit=4096, write_batch_size=50)
write("arrow_plain.parquet", compression="none", use_dictionary=False, column_encoding={"flag": "RLE"})
write("arrow_gzip.parquet", compression="gzip")
# Pages of the second version, which pyarrow has written unasked since its version 27.
write("arrow_pages_v2.parquet", compression="snappy", data_page_version="2.0", data_page_size=1024, write_batch_size=50)
write("arrow_pages_v2_plain.parquet", compression="none", data_page_version="2.0", use_dictionary=False)
write("arrow_int96.parquet", data=table().select(["id", "stamp"]), compression="snappy", use_deprecated_int96_timestamps=True)
write("arrow_empty.parquet", data=table(0), compression="snappy")
# Small enough for a test to damage every byte of it in turn.
write("arrow_small.parquet", data=table(SMALL), compression="snappy")

# What is not read.
write("arrow_zstd.parquet", data=table(SMALL), compression="zstd")
write("arrow_delta.parquet", data=table(SMALL), compression="snappy", use_dictionary=False, column_encoding={"big": "DELTA_BINARY_PACKED"})

# A group that may be absent, with a member that may be: three levels of definition. And a list.
numbers = range(ROWS)
nested = pyarrow.table(
    {
        "id": pyarrow.array(list(numbers), pyarrow.int64()),
        "point": pyarrow.array(
            [None if nothing_at(4, n) else {"x": n, "label": None if nothing_at(3, n) else f"p{n}"} for n in numbers],
            pyarrow.struct([pyarrow.field("x", pyarrow.int32(), nullable=False), pyarrow.field("label", pyarrow.string())]),
        ),
        "tags": pyarrow.array([[f"t{n}"] * (n % 3) for n in numbers], pyarrow.list_(pyarrow.string())),
    }
)
write("arrow_nested.parquet", data=nested, compression="snappy")



def words(n):
    """No list, an empty one, and lists with a null among their elements."""
    return None if nothing_at(5, n) else [None if nothing_at(4, n + i) else f"w{n}-{i}" for i in range(n % 4)]


def entries(n):
    """A list of groups, of which one may be absent and one may have an absent member."""
    if nothing_at(7, n):
        return None
    return [None if nothing_at(6, n + i) else {"key": f"k{i}", "count": None if nothing_at(3, n + i) else n + i} for i in range(n % 5)]


def lists(rows):
    numbers = range(rows)
    return pyarrow.table(
        {
            "id": pyarrow.array(list(numbers), pyarrow.int64()),
            "words": pyarrow.array([words(n) for n in numbers], pyarrow.list_(pyarrow.string())),
            "numbers": pyarrow.array([list(range(n, n + n % 3)) for n in numbers], pyarrow.list_(pyarrow.field("element", pyarrow.int32(), nullable=False))),
            "entries": pyarrow.array([entries(n) for n in numbers], pyarrow.list_(pyarrow.struct([("key", pyarrow.string()), ("count", pyarrow.int64())]))),
            "pairs": pyarrow.array(
                [None if nothing_at(6, n) else [(f"p{i}", None if nothing_at(4, n + i) else i) for i in range(n % 3)] for n in numbers],
                pyarrow.map_(pyarrow.string(), pyarrow.int32()),
            ),
            # A list in a group: absent with the group, and absent on its own.
            "outer": pyarrow.array([None if nothing_at(4, n) else {"words": words(n)} for n in numbers], pyarrow.struct([("words", pyarrow.list_(pyarrow.string()))])),
            "none": pyarrow.array([None] * rows, pyarrow.list_(pyarrow.string())),
            # Lists within lists, which are not read.
            "grid": pyarrow.array([[[n]] for n in numbers], pyarrow.list_(pyarrow.list_(pyarrow.int32()))),
        },
        schema=pyarrow.schema(
            [
                pyarrow.field("id", pyarrow.int64()),
                pyarrow.field("words", pyarrow.list_(pyarrow.string())),
                pyarrow.field("numbers", pyarrow.list_(pyarrow.field("element", pyarrow.int32(), nullable=False)), nullable=False),
                pyarrow.field("entries", pyarrow.list_(pyarrow.struct([("key", pyarrow.string()), ("count", pyarrow.int64())]))),
                pyarrow.field("pairs", pyarrow.map_(pyarrow.string(), pyarrow.int32())),
                pyarrow.field("outer", pyarrow.struct([("words", pyarrow.list_(pyarrow.string()))])),
                pyarrow.field("none", pyarrow.list_(pyarrow.string())),
                pyarrow.field("grid", pyarrow.list_(pyarrow.list_(pyarrow.int32()))),
            ]
        ),
    )


write("arrow_lists.parquet", data=lists(ROWS), compression="snappy", data_page_size=1024, write_batch_size=50)
write("arrow_lists_plain.parquet", data=lists(ROWS), compression="none", use_dictionary=False)
write("arrow_lists_pages_v2.parquet", data=lists(ROWS), compression="snappy", data_page_version="2.0", data_page_size=1024, write_batch_size=50)
write("arrow_lists_empty.parquet", data=lists(0), compression="snappy")
# As arrow_small.parquet, for a test to damage.
write("arrow_lists_small.parquet", data=lists(30), compression="snappy")

# The same rows from another writer.
connection = duckdb.connect()
connection.register("lists_fixture", lists(ROWS))
connection.execute(f"COPY (SELECT * FROM lists_fixture ORDER BY id) TO '{HERE / 'duckdb_lists.parquet'}' (FORMAT parquet, COMPRESSION snappy, ROW_GROUP_SIZE 1024)")
connection.register("fixture", table().drop_columns(["fixed"]))
for name, codec in (("duckdb_snappy.parquet", "snappy"), ("duckdb_plain.parquet", "uncompressed")):
    connection.execute(
        f"COPY (SELECT * FROM fixture ORDER BY id) TO '{HERE / name}' (FORMAT parquet, COMPRESSION {codec}, ROW_GROUP_SIZE 1024)"
    )

# Blocks for the snappy package: text that repeats, bytes that do not, a long run, and nothing.
blocks = {
    "text": b"".join(b"The quick brown fox jumps over the lazy dog, line %d.\n" % (n % 17) for n in range(400)),
    "noise": bytes((n * 197 + n * n * 31 + (n >> 3)) % 256 for n in range(5000)),
    "run": b"a" * 100000 + b"b",
    "empty": b"",
}
SNAPPY.mkdir(parents=True, exist_ok=True)
for name, block in blocks.items():
    (SNAPPY / f"{name}.bin").write_bytes(block)
    (SNAPPY / f"{name}.snappy").write_bytes(pyarrow.compress(block, codec="snappy", asbytes=True))
