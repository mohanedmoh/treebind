# 0106. The agent keeps pages that the kernel may take beside a Git that looks at many files

- Status: accepted
- Date: 2026-12-24
- Issue: #50
- Extends: [ADR 0104](0104-many-files-at-once-fit-the-default-memory-of-the-sync-container.md), which made the files that change at once
  fit the default memory. This is about the files that a directory has, changed or not

## Context

A directory of 100,000 files on ext4 got the sync container killed for memory at its default limit of 128 MiB, in the first checkout and
then at the scans, 6 times in 40 seconds, although nothing changed and Git itself held 28 MiB. The kernel's report says why:

- The kernel keeps what it learns of each file that a program looks at, about 1.3 KiB for a file on ext4, and counts it for the
  container. A scan looks at each file of the directory.
- That memory is the kernel's to take back, and nearly every request for memory makes it do so when the container is at its limit. But ext4
  makes the request for the next file with `GFP_NOFS`, which must not go into the file system, and so cannot take it back. It can only take
  pages of files. When the container has none of these either, the kernel kills.
- XFS, NFS and tmpfs make an ordinary request there. They do not have the problem.

A higher limit moves the size at which it happens, and does not end it.

## Decision

**On ext4, in a container with a memory limit, the agent keeps pages of a file in memory while a step runs that looks at the files, and
Git looks at them with one thread.**

- The file has no name and no content, so nobody sees it on the volume and it takes no room there. It has a quarter of the limit, and 16 MiB
  at most.
- The kernel takes those pages for the request of ext4. The agent looks every 5 milliseconds which are gone, and has them read in again by
  page faults. The request of a page fault is an ordinary one, and it is the one that takes back what is held of the files.
- A step is a try of the checkout, a pull, or a scan with the commit and the push after it. The agent looks at the files too between its
  Git commands, at each file that changed, and that is the same request.
- The pages are the first that the kernel takes: only the ones that are gone are read in, and none stays mapped or counts as used. The
  kernel keeps what was used twice, and takes the pages that Git works with instead, which then have to come from the disk again. A kernel
  before 5.14 has no request for such page faults (`MADV_POPULATE_READ`). There the pages are read, which serves the same end and is
  slower.
- It begins when the container holds more than a quarter of its limit, which a small directory does not reach with the default limit. Half
  would be too late for a container that was started again: what the kernel held for the one before stays counted for the pod, which has a
  limit too. With 64 MiB or less, the agent and its Git alone can hold a quarter.
- With up to 20 threads, Git asks for the memory of so many files at once that the pages are gone before the agent looks again
  (`core.preloadIndex`). One thread is as fast while the kernel still holds what it learned of the files, 0.3 seconds for 100,000, and
  takes twice as long when it has to read that again, 1.2 seconds.

40,000 files in a container of 56 MiB, which are the same proportions, with Git alone:

| How Git looks at them | Looks | Killed |
| :-- | --: | --: |
| As it does by itself | 31 | 27 |
| With one thread | 74 | 16 |
| As it does by itself, beside 32 MiB of pages | 19 | 2 |
| With one thread, beside 16 or 32 MiB of pages | 108 | 0 |

Not chosen:

- **A higher default limit.** It costs every Treebind memory, and only moves the size.
- **Memory of the agent itself in place of pages of a file.** The kernel cannot take it back, and to ask for it can be the request that gets
  the container killed.
- **`memory.reclaim` of the cgroup**, with which a container could have the memory taken back. The kernel has it since 5.19, and a
  container cannot write it.
- **On every file system.** XFS, NFS and tmpfs do not need it, and on a network file system Git's threads are what makes a scan fast.

## Consequences

- In 128 MiB, a checkout of 100,000, 200,000 and 300,000 files on ext4 and a minute of scans after it had no kill. Before, 100,000 files had one
  kill in the checkout and 6 in 40 seconds of scans.
- It makes the kill rare, and not impossible: the agent has to get a processor before the pages are used up, which can take Git some tens of
  milliseconds. A pod with 100,000 or 200,000 files, whose container was ended 17 times on a machine that was busy with other work, was
  killed for memory after 2 of them. It started again and went on. With every processor busy and the agent at its default request, a
  quarter of the pages and more were always there. Neither 32 MiB of pages nor a second thread that looks at them left more.
- The files are not the only thing that a large directory needs memory for. A pull and a repack hold a list of all of them, so
  [the sizes that were measured](../checkout.md#many-files-at-once) are smaller than those numbers.
- The agent reads pages all the time that a step runs in a container that holds more than a quarter of its limit. They come from a file
  without content, so nothing is read from the disk. With all of them there, looking at them takes 2 or 3 percent of a processor.
- To refill the pages only when half of them are gone takes less work, about a fifth of the processor time that the agent uses there. It was
  tried, and the container was killed once with 100,000 files and once with 200,000.
- An end-to-end spec holds this: a directory of 50,000 files in 64 MiB, in which an application works for a minute. Without the cushion the
  container is killed.
- The agent tells by the type of the file system whether this is needed. Another one that asks for memory in the way of ext4 has to be
  added. CephFS was not tried.
