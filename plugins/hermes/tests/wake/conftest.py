import pathlib
import sys

import pytest

import pkg

HERE = pathlib.Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))

from kernel_stub import Kernel, write_key  # noqa: E402


def load_wake():
    """The plugin's wake part, from a fresh import of the whole plugin."""
    return pkg.load().wake


@pytest.fixture
def kernel():
    k = Kernel()
    yield k
    k.stop()


@pytest.fixture
def wake(kernel):
    write_key(kernel.url)
    return load_wake()
