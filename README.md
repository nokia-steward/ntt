[![CI](https://github.com/nokia-steward/ntt/actions/workflows/ci.yml/badge.svg?branch=master)](https://github.com/nokia-steward/ntt/actions/workflows/ci.yml)
[![Build Status](https://travis-ci.com/nokia/ntt.svg?branch=master)](https://travis-ci.com/nokia/ntt)

<p align="center">
<img src="https://nokia.github.io/ntt/static/ntt.png"/><br>
<b>
<a href="https://nokia.github.io/ntt/">Documentation</a>&nbsp;&nbsp;|&nbsp;&nbsp;
<a href="#install">Installation</a>&nbsp;&nbsp;|&nbsp;&nbsp;
<a href="#contact-us">Contact</a>&nbsp;&nbsp;|&nbsp;&nbsp;
<a href="https://github.com/nokia/ntt/blob/master/CONTRIBUTING.md">Contribute</a>
</b>
<br>
<br>
<br>
</p>

<img width="40%" align="right" src="https://nokia.github.io/ntt/static/highlight.png"/>


**ntt** is a free and open toolset for language agnostic testing with
[TTCN-3](https://nokia.github.io/ntt#whats-ttcn-3). It provides IDE support,
code generators and much more. Have a look at the
[documentation](https://nokia.github.io/ntt) page for further details.

**ntt** is written in native Go and has full support for
[TTCN-3 Core Language Specification v4.11.1](https://www.etsi.org/deliver/etsi_es/201800_201899/20187301/04.11.01_60/es_20187301v041101p.pdf) and various extensions. Without cutting corners, it is one of the
fastest TTCN-3 tools available


# Install

The [Visual Studio Code
Extension](https://marketplace.visualstudio.com/items?itemName=Nokia.ttcn3) and
the [vim-lsp-settings](https://github.com/mattn/vim-lsp-settings) should install
and update ntt automatically. But it's also possible to install ntt manually.

You can choose between installing the pre-built binaries or compiling NTT from
source. Using the binaries is usually easier. Compiling from source means you
have more control.

Please note, ntt helper tools, like the `FindNTT.cmake` or `ntt-mcov` are not
included in pre-built binary packages, yet. Consider building from source.


## Install pre-built binaries

We provide pre-built binaries for Mac, Windows and Linux and for various architectures:

<a href="https://github.com/nokia/ntt/releases/latest/"><img align="center" src="resources/assets.png"></a>


**Windows Installer**

We provide a [Microsoft Windows
Installer](https://github.com/nokia/ntt/releases/latest/download/ntt.msi). The
advantage of this installer is it configures your PATH settings, so ntt is
reachable from shells. This allows you to start hacking without any ado.

We have not signed the installer, though.


**Debian Packages**

Download the .deb package from the
[releases](https://github.com/nokia/ntt/releases) page and install with `dpkg -i`.


**RPM Packages**

Download the .rpm package from the
[releases](https://github.com/nokia/ntt/releases) page and install with package
manager of your choice. You can also install directly from the internet:

    sudo dnf install https://github.com/nokia/ntt/releases/latest/download/ntt.x86_64.rpm


## Go Get Method

If you have Go installed, you may easily install our commands by using the go-get method:

     go install github.com/nokia/ntt@latest

However note, this will install latest ntt from master branch and thus the
version might not be correct:

    $ ntt version
    ntt dev, commit none, built at unknown


## Compiling from Source

**ntt** requires a [Go compiler](https://golang.org/dl/) >= 1.25, git and make to
build. To build and install simply call:

	make
	sudo make install

You may control installation by specifying PREFIX and DESTDIR variables. For example:

	make PREFIX=/
	make install DESTDIR=$HOME/.local


# Run your first TTCN-3 test

This example uses the built-in virtual machine to run a test locally.
Start in the root of a checkout of this repository. In a POSIX shell,
build a standalone binary in a new directory. Disabling cgo for this
build lets you try the example without installing GMP.

```sh
mkdir quickstart
CGO_ENABLED=0 go build -o quickstart/ntt .
cd quickstart
```

Save the following module as `Hello.ttcn3` in that directory. The test runs
on a component named `Main` and sets its verdict by checking a sum.

```ttcn3
module Hello {
    type component Main {}

    testcase checkSum() runs on Main {
        var integer sum := 2 + 3;
        if (sum == 5) {
            setverdict(pass, "The sum is 5");
        } else {
            setverdict(fail, "Unexpected sum");
        }
    }
}
```

List the test cases, then run the one named `Hello.checkSum`:

```sh
./ntt list tests Hello.ttcn3
./ntt run --format plain Hello.ttcn3 -- Hello.checkSum
```

The first command prints `Hello.checkSum`, the module name followed by the
test case name. In the second command, `--` separates the input files from
the test IDs. Look for the final `tcfi` event in the log. Its line ends in
`|Hello.checkSum|pass` and the command exits with status 0.

To see a failure, change `2 + 3` to `2 + 4` in the source and repeat the
run command. The verdict changes to `fail` and the exit status to 1.
Restore the original sum and run again to get a passing test.


# Contact us

If you have questions, you are welcome to contact us at
[ntt@groups.io](mailto:ntt@groups.io).

You want to contribute? That's great! Kindly read our [contribution
guide](https://github.com/nokia/ntt/blob/master/CONTRIBUTING.md) for more
details.


# Project Status

**ntt** is used by Nokia 4G and 5G in production. By developers and also by our
build automation environment, running millions of TTCN-3 tests per day.  
But **ntt** is still in development and not all features have the same good
test coverage. We recommend verifying ntt functionality before using it in your
automation environment.

## License

This project is licensed under the BSD-3-Clause license - see the [LICENSE](https://github.com/nokia/ntt/blob/master/LICENSE).
