package store

// diskFreeBytes reports the bytes available to the user on the filesystem that
// holds path, or ok=false where the platform cannot report them. It is a
// variable so tests pin the answer instead of filling a disk;
// filesystemFreeBytes is the platform implementation.
var diskFreeBytes = filesystemFreeBytes
