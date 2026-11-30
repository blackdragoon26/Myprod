"""Read or replace one regular file beneath the active workspace as its user."""
import os
import secrets
import stat
import sys

LIMIT = 4 << 20
operation, path, expected = sys.argv[1:]
parts = path.split("/")
if not parts or any(part in ("", ".", "..") for part in parts):
    sys.exit(2)

directory = os.open("/workspace/data", os.O_DIRECTORY | os.O_NOFOLLOW)
for part in parts[:-1]:
    if operation == "put":
        try:
            os.mkdir(part, 0o700, dir_fd=directory)
        except FileExistsError:
            pass
    child = os.open(part, os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=directory)
    os.close(directory)
    directory = child

if operation == "get":
    fd = os.open(parts[-1], os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=directory)
    with os.fdopen(fd, "rb") as f:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            sys.exit(2)
        data = f.read(LIMIT + 1)
        if len(data) > LIMIT:
            sys.exit(2)
        sys.stdout.buffer.write(data)
elif operation == "put":
    data = sys.stdin.buffer.read(LIMIT + 1)
    if len(data) > LIMIT or len(data) != int(expected):
        sys.exit(2)
    tmp = ".upload-" + secrets.token_hex(16)
    fd = os.open(tmp, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600, dir_fd=directory)
    try:
        with os.fdopen(fd, "wb") as f:
            f.write(data)
            f.flush()
            os.fsync(f.fileno())
        os.replace(tmp, parts[-1], src_dir_fd=directory, dst_dir_fd=directory)
        os.fsync(directory)
    finally:
        try:
            os.unlink(tmp, dir_fd=directory)
        except FileNotFoundError:
            pass
else:
    sys.exit(2)
