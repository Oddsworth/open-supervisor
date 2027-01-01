# Changelog

## [1.12.4](https://github.com/Oddsworth/open-supervisor/compare/v1.12.3...v1.12.4) (2027-01-01)

### Bug Fixes

* **engine:** don't count skipped checks as results ([#203](https://github.com/Oddsworth/open-supervisor/issues/203)) ([a23f9fc](https://github.com/Oddsworth/open-supervisor/commit/a23f9fc89913a96b73c934863c689188f3332dd4))
* **engine:** name the PR its checks ran on, and don't report merges from before the claim ([#199](https://github.com/Oddsworth/open-supervisor/issues/199)) ([64fe01e](https://github.com/Oddsworth/open-supervisor/commit/64fe01efd4a58e5685eeba4a6eaee42ef01b3447))
* **playbooks:** tell agents to link files by commit so links outlive the branch ([#204](https://github.com/Oddsworth/open-supervisor/issues/204)) ([f3fdb61](https://github.com/Oddsworth/open-supervisor/commit/f3fdb6194d4fb1eef932aedea27217160f72fd7a))
* **toolbelt:** mark where a thread ends and word empty lists so they can't read as a comment ([#198](https://github.com/Oddsworth/open-supervisor/issues/198)) ([42e9020](https://github.com/Oddsworth/open-supervisor/commit/42e902064b7faf3abfddc55619685e71ba81d696))
* **waits:** let a wait name a held issue and follow it when it starts ([#200](https://github.com/Oddsworth/open-supervisor/issues/200)) ([8ace506](https://github.com/Oddsworth/open-supervisor/commit/8ace5068ee7efcfc905c491885aea5a909167481)), closes [scheduled#77](https://github.com/Oddsworth/scheduled/issues/77)

## [1.12.3](https://github.com/Oddsworth/open-supervisor/compare/v1.12.2...v1.12.3) (2026-12-29)

### Bug Fixes

* **engine:** hold a new agent task while a disk is short of space ([#192](https://github.com/Oddsworth/open-supervisor/issues/192)) ([8090307](https://github.com/Oddsworth/open-supervisor/commit/809030762ff47b615ef4c76c5a6ef31329f4a547))
* **engine:** tell a building agent when a check that started after the pass finishes ([#190](https://github.com/Oddsworth/open-supervisor/issues/190)) ([4e279e4](https://github.com/Oddsworth/open-supervisor/commit/4e279e436cbe0e807ef3ece5d907f3412b7347f0))
* **worktree:** notice when an issue's branch was deleted on the remote ([#194](https://github.com/Oddsworth/open-supervisor/issues/194)) ([121c6e4](https://github.com/Oddsworth/open-supervisor/commit/121c6e4518be8ae8507f5d0c7aca08a8d34fa7e8))

## [1.12.2](https://github.com/Oddsworth/open-supervisor/compare/v1.12.1...v1.12.2) (2026-12-24)

### Bug Fixes

* **engine:** act at once on issues moved to, or changed in, the scheduled tracker ([#184](https://github.com/Oddsworth/open-supervisor/issues/184)) ([a028e9c](https://github.com/Oddsworth/open-supervisor/commit/a028e9c912fbfd97029a6eed8ad9d0cea873d732))
* **engine:** keep a held issue held when its hold marker is lost ([#182](https://github.com/Oddsworth/open-supervisor/issues/182)) ([1e1dee5](https://github.com/Oddsworth/open-supervisor/commit/1e1dee599b3470f2d7697fb87aa0b291c78c7895))
* **engine:** keep waiting for an issue to close when it is transferred ([#183](https://github.com/Oddsworth/open-supervisor/issues/183)) ([3d1d29b](https://github.com/Oddsworth/open-supervisor/commit/3d1d29be6f50c1282a411db4a11e53250df458d0))
* **engine:** report a PR's conflict or missing checks to its agent only once ([#186](https://github.com/Oddsworth/open-supervisor/issues/186)) ([158e1c8](https://github.com/Oddsworth/open-supervisor/commit/158e1c830179337e99bd32ce190bc43fc53b3f91))
* **toolbelt:** let agent issue view and comment reach a held issue in the scheduled tracker ([#188](https://github.com/Oddsworth/open-supervisor/issues/188)) ([b8a29ae](https://github.com/Oddsworth/open-supervisor/commit/b8a29aefd907fbd7c4a334926a4093eabbb54cf6)), closes [owner/repo#12](https://github.com/owner/repo/issues/12)

## [1.12.1](https://github.com/Oddsworth/open-supervisor/compare/v1.12.0...v1.12.1) (2026-12-21)

### Bug Fixes

* **github:** treat an issue transferred to another repo as closed ([#178](https://github.com/Oddsworth/open-supervisor/issues/178)) ([1e0bdd2](https://github.com/Oddsworth/open-supervisor/commit/1e0bdd2d237aebfb927c11c706d248b5bc8f9f0d))

## [1.12.0](https://github.com/Oddsworth/open-supervisor/compare/v1.11.0...v1.12.0) (2026-12-21)

### Features

* hold future work in a second tracker, opening it in the main tracker when due ([#173](https://github.com/Oddsworth/open-supervisor/issues/173)) ([4a50bc6](https://github.com/Oddsworth/open-supervisor/commit/4a50bc6e526ac22793fa05a5ebdddb5a44059303)), closes [#172](https://github.com/Oddsworth/open-supervisor/issues/172)
* **tasks:** let agent task start --light skip the host's load for work done elsewhere ([#159](https://github.com/Oddsworth/open-supervisor/issues/159)) ([4fa9dff](https://github.com/Oddsworth/open-supervisor/commit/4fa9dff8e0401a5d751ae0fa62331c9fbac471a8))
* **toolbelt:** let an agent merge its PR when the owner tells it to ([#165](https://github.com/Oddsworth/open-supervisor/issues/165)) ([7de2d1b](https://github.com/Oddsworth/open-supervisor/commit/7de2d1ba00a6e53f6325ff416dafaa19bd7d70e2))

### Bug Fixes

* **engine:** end a job wait only on a run that starts after the wait is set ([#167](https://github.com/Oddsworth/open-supervisor/issues/167)) ([a5007c6](https://github.com/Oddsworth/open-supervisor/commit/a5007c64778d996a44df3716bbe0e7aa26cd14e6))
* **engine:** hold a stacked PR's conflict while the PR it is built on conflicts ([#157](https://github.com/Oddsworth/open-supervisor/issues/157)) ([7b5d4fc](https://github.com/Oddsworth/open-supervisor/commit/7b5d4fcd024bbab5c506319ee350b70e39842f41))
* **engine:** promise an agent its .local/ back only when it was kept ([#155](https://github.com/Oddsworth/open-supervisor/issues/155)) ([09389c2](https://github.com/Oddsworth/open-supervisor/commit/09389c25b83501f067724382f2cfc815988aee3f)), closes [#3452](https://github.com/Oddsworth/open-supervisor/issues/3452) [#3453](https://github.com/Oddsworth/open-supervisor/issues/3453) [#152](https://github.com/Oddsworth/open-supervisor/issues/152)
* **playbooks:** warn that the per-turn web search budget is shared by subagents ([#154](https://github.com/Oddsworth/open-supervisor/issues/154)) ([fe04aa7](https://github.com/Oddsworth/open-supervisor/commit/fe04aa726b5a94d7efa427d7c771ea8120ba6e01))
* **tasks:** keep how a task that ends at once ended ([#161](https://github.com/Oddsworth/open-supervisor/issues/161)) ([b51df50](https://github.com/Oddsworth/open-supervisor/commit/b51df50d6d024250f9fa6b77cd8512b7785d490d)), closes [#160](https://github.com/Oddsworth/open-supervisor/issues/160)
* **toolbelt:** run a task from the checkout's root when its command's paths only resolve there ([#171](https://github.com/Oddsworth/open-supervisor/issues/171)) ([2894dc6](https://github.com/Oddsworth/open-supervisor/commit/2894dc6b96d69743b8c3f3a8bc9d087c65f553b6))
* **worktree:** keep a finished issue's .local/ for two weeks so a later comment gets it back ([#163](https://github.com/Oddsworth/open-supervisor/issues/163)) ([3d17132](https://github.com/Oddsworth/open-supervisor/commit/3d1713238ae44e47f23cd2376adf3b5a642af6f0)), closes [#162](https://github.com/Oddsworth/open-supervisor/issues/162)

## [1.11.0](https://github.com/alsiola/open-supervisor/compare/v1.10.0...v1.11.0) (2026-12-11)

### Features

* **toolbelt:** let agents rerun a PR's failed checks with agent checks rerun ([#151](https://github.com/alsiola/open-supervisor/issues/151)) ([1c0ebeb](https://github.com/alsiola/open-supervisor/commit/1c0ebeb034634ce6d28d97b73ae3c138db4c71bf)), closes [#150](https://github.com/alsiola/open-supervisor/issues/150)

### Bug Fixes

* **engine:** tell an agent when a queued deploy reports after another check failed ([#141](https://github.com/alsiola/open-supervisor/issues/141)) ([390c88c](https://github.com/alsiola/open-supervisor/commit/390c88cbc26d1f67eefc57a1b496c3649d7e0116))
* **tasks:** give a task the supervisor starts later the agent's environment ([#149](https://github.com/alsiola/open-supervisor/issues/149)) ([20cce49](https://github.com/alsiola/open-supervisor/commit/20cce4918dc654616c6048cca369b4f31b0e6536))
* **waits:** read job names with spaces and report wait markers that can't be read ([#143](https://github.com/alsiola/open-supervisor/issues/143)) ([c63737f](https://github.com/alsiola/open-supervisor/commit/c63737f4237708ff751c10c45aafe23dde3faa46))
* **worktree:** keep an open issue's .local/ when its worktree is removed for space ([#147](https://github.com/alsiola/open-supervisor/issues/147)) ([79a1632](https://github.com/alsiola/open-supervisor/commit/79a16321ed6a14a76f3eafe8a09c7cd5eba22f19)), closes [#2947](https://github.com/alsiola/open-supervisor/issues/2947) [#146](https://github.com/alsiola/open-supervisor/issues/146) [#141](https://github.com/alsiola/open-supervisor/issues/141)
* **worktree:** keep worktrees that held tasks need when the disk is full ([#140](https://github.com/alsiola/open-supervisor/issues/140)) ([327df39](https://github.com/alsiola/open-supervisor/commit/327df3956d42736b367a4012e594408f55816da8))
* **worktree:** stop jobs on the same minute failing their checkout on a fetch race ([#145](https://github.com/alsiola/open-supervisor/issues/145)) ([0fc6219](https://github.com/alsiola/open-supervisor/commit/0fc62196930d8604ce7acaa57625b1acf66a945f))

## [1.10.0](https://github.com/alsiola/open-supervisor/compare/v1.9.1...v1.10.0) (2026-11-20)

### Features

* **toolbelt:** give a PR opened outside an issue an issue to own it ([#135](https://github.com/alsiola/open-supervisor/issues/135)) ([13c5b9f](https://github.com/alsiola/open-supervisor/commit/13c5b9ff7d03e2cf42ab604030394ab0cff31f68))
* **toolbelt:** let an agent edit a comment it posted with agent issue comment --edit ([#137](https://github.com/alsiola/open-supervisor/issues/137)) ([dc1e5a2](https://github.com/alsiola/open-supervisor/commit/dc1e5a25f3371e0ca1b53bb427ba74eca5d92f2d)), closes [#136](https://github.com/alsiola/open-supervisor/issues/136)

## [1.9.1](https://github.com/alsiola/open-supervisor/compare/v1.9.0...v1.9.1) (2026-11-19)

### Bug Fixes

* **engine:** wake an agent when a late required check reports, and say a deploy may be queued ([#131](https://github.com/alsiola/open-supervisor/issues/131)) ([5c6613a](https://github.com/alsiola/open-supervisor/commit/5c6613ad4b765ecbb6fed6ba835a870073e882ed)), closes [#128](https://github.com/alsiola/open-supervisor/issues/128)
* **github:** retry an attachment upload when the attachments branch moved under it ([#133](https://github.com/alsiola/open-supervisor/issues/133)) ([5d1e72a](https://github.com/alsiola/open-supervisor/commit/5d1e72a61ea3437c1b611737b368dbf9e7878268))
* **toolbelt:** retry agent commands' API calls that fail with a timeout or 5xx ([#130](https://github.com/alsiola/open-supervisor/issues/130)) ([7d98dc0](https://github.com/alsiola/open-supervisor/commit/7d98dc0016420c092a0cd33dbaf75cd2ff4dc126)), closes [#129](https://github.com/alsiola/open-supervisor/issues/129)
* **worktree:** set up two issues' worktrees at once without one failing on the other's ([#127](https://github.com/alsiola/open-supervisor/issues/127)) ([f9cd244](https://github.com/alsiola/open-supervisor/commit/f9cd244745272a5549ae31c34c19b20412fba263)), closes [#126](https://github.com/alsiola/open-supervisor/issues/126)

## [1.9.0](https://github.com/alsiola/open-supervisor/compare/v1.8.0...v1.9.0) (2026-11-11)

### Features

* **engine:** tell an agent when its PR conflicts with the base branch ([#125](https://github.com/alsiola/open-supervisor/issues/125)) ([1880d84](https://github.com/alsiola/open-supervisor/commit/1880d8405fddc243660876b6c20748c7d0dbd6ab))
* **jobs:** let a priority job come first on the host ([#115](https://github.com/alsiola/open-supervisor/issues/115)) ([ef61e79](https://github.com/alsiola/open-supervisor/commit/ef61e79b57a8118af63f2c497f527dfa247bb352))
* **wait:** add --all so a wait or held issue starts only once every condition is met ([#119](https://github.com/alsiola/open-supervisor/issues/119)) ([346c8d7](https://github.com/alsiola/open-supervisor/commit/346c8d74980c2ed8aecd8262a8c4f9db1c81f2d9)), closes [#116](https://github.com/alsiola/open-supervisor/issues/116)

### Bug Fixes

* **engine:** hand bots' PR reviews to the agent, and let a project list bots that count ([#124](https://github.com/alsiola/open-supervisor/issues/124)) ([05d0505](https://github.com/alsiola/open-supervisor/commit/05d0505b7c7dfb07e59034eedf994251a64307eb))
* **engine:** report failed checks whatever state the issue is in ([#123](https://github.com/alsiola/open-supervisor/issues/123)) ([f160b09](https://github.com/alsiola/open-supervisor/commit/f160b093b0c3c4df214d337651bb0324df06d5db))
* **tasks:** stop reporting a task dropped before it started as having run ([#118](https://github.com/alsiola/open-supervisor/issues/118)) ([a3918f8](https://github.com/alsiola/open-supervisor/commit/a3918f88cd7fb1a01d80a754ff1040ccd33ffda0))

## [1.8.0](https://github.com/alsiola/open-supervisor/compare/v1.7.0...v1.8.0) (2026-11-09)

### Features

* **tasks:** start a held task with agent task start --now and drop it with agent task stop ([#113](https://github.com/alsiola/open-supervisor/issues/113)) ([8eb6b48](https://github.com/alsiola/open-supervisor/commit/8eb6b48a54f761692f87e42d9d044278b84d7f80))

### Bug Fixes

* **toolbelt:** print a held issue's key on the same line as its hold ([#112](https://github.com/alsiola/open-supervisor/issues/112)) ([89b27e8](https://github.com/alsiola/open-supervisor/commit/89b27e85782f289bca6f4973f568be399ed8c03c))

## [1.7.0](https://github.com/alsiola/open-supervisor/compare/v1.6.1...v1.7.0) (2026-11-07)

### Features

* run jobs, agent tasks and worktree setup at a lower priority ([#108](https://github.com/alsiola/open-supervisor/issues/108)) ([3a5a702](https://github.com/alsiola/open-supervisor/commit/3a5a70262ee62ac7dac243bff0ce7fc3df7c3347))
* **tasks:** hold agent tasks while the host is busy ([#96](https://github.com/alsiola/open-supervisor/issues/96)) ([cc70cab](https://github.com/alsiola/open-supervisor/commit/cc70cab9ab5a9d5ab1b116acd577a5225b306901))
* **worktree:** free disk by evicting parked worktrees and stopping orphaned processes ([#106](https://github.com/alsiola/open-supervisor/issues/106)) ([304ef2f](https://github.com/alsiola/open-supervisor/commit/304ef2f0d22c90b413dc67c7e713c3e090d0eb33)), closes [#105](https://github.com/alsiola/open-supervisor/issues/105)

### Bug Fixes

* **engine:** hold new issues while the disk has no room for their worktrees ([#102](https://github.com/alsiola/open-supervisor/issues/102)) ([90772d1](https://github.com/alsiola/open-supervisor/commit/90772d13765d42a87698a8a01fef721a5a67ae9e))
* **engine:** push agents' branches over HTTPS when the remote is SSH on GitHub ([#101](https://github.com/alsiola/open-supervisor/issues/101)) ([a7d1afd](https://github.com/alsiola/open-supervisor/commit/a7d1afd6ec0d181bd5ba1c1fceb8bf566fb95c88))
* **engine:** stop the reconcile replaying a wait the agent has replaced ([#104](https://github.com/alsiola/open-supervisor/issues/104)) ([fbbdede](https://github.com/alsiola/open-supervisor/commit/fbbdede93428d014c3eeb50bdc4b5d4a8d95a9dd))
* **tasks:** say which signal killed a task instead of exit -1 ([#103](https://github.com/alsiola/open-supervisor/issues/103)) ([fff8d8a](https://github.com/alsiola/open-supervisor/commit/fff8d8a7558ceee9c957299d5b36c76c6d80ea7b))

## [1.6.1](https://github.com/alsiola/open-supervisor/compare/v1.6.0...v1.6.1) (2026-11-05)

### Bug Fixes

* **engine:** give each issue its own time to read its comments in a reconcile ([#91](https://github.com/alsiola/open-supervisor/issues/91)) ([4f7a295](https://github.com/alsiola/open-supervisor/commit/4f7a295786f83b4a12aae5c031f0e9bd7e6baa09))
* **engine:** stop the reconcile reading issues and PRs closed over an hour ago ([#94](https://github.com/alsiola/open-supervisor/issues/94)) ([51fb675](https://github.com/alsiola/open-supervisor/commit/51fb67597098aedd8bc53352b904902a4945392a))
* **engine:** take a building turn with nothing to wake it as help ([#92](https://github.com/alsiola/open-supervisor/issues/92)) ([ee7b4b8](https://github.com/alsiola/open-supervisor/commit/ee7b4b8cbd489272d5e1db35cb1296c7bbcf4ed3))
* **worktree:** spare the rest of the calling command when agent worktree remove stops processes ([#88](https://github.com/alsiola/open-supervisor/issues/88)) ([c2320da](https://github.com/alsiola/open-supervisor/commit/c2320da5b8293fcb68eb5576cad0b6bd05d77966))

## [1.6.0](https://github.com/alsiola/open-supervisor/compare/v1.5.1...v1.6.0) (2026-10-30)

### Features

* **toolbelt:** let agent pr create --partial open a PR that leaves its issue open on merge ([#84](https://github.com/alsiola/open-supervisor/issues/84)) ([4d083d7](https://github.com/alsiola/open-supervisor/commit/4d083d7651dadbd2e0cca90355da7c1cbf4dd143))

### Bug Fixes

* keep ambient shares in their project and never wake an agent for another agent's comment ([#82](https://github.com/alsiola/open-supervisor/issues/82)) ([11f8897](https://github.com/alsiola/open-supervisor/commit/11f88978faaf44c51b7d5637de491c34d6445f7b)), closes [#81](https://github.com/alsiola/open-supervisor/issues/81)
* **worktree:** add the worktree again when its folder holds no checkout ([#86](https://github.com/alsiola/open-supervisor/issues/86)) ([5666649](https://github.com/alsiola/open-supervisor/commit/56666497f75e065fd2d7ec17194a7a84289f9e10))

## [1.5.1](https://github.com/alsiola/open-supervisor/compare/v1.5.0...v1.5.1) (2026-10-27)

### Bug Fixes

* **engine:** hold an agent at its usage limit before its turn is marked failed ([#80](https://github.com/alsiola/open-supervisor/issues/80)) ([eda6159](https://github.com/alsiola/open-supervisor/commit/eda6159bcc832b8c9f6c4d8c5c2cc4652b474adb))

## [1.5.0](https://github.com/alsiola/open-supervisor/compare/v1.4.0...v1.5.0) (2026-10-27)

### Features

* share agents' findings with the other issues they bear on, as an opt-in coordination mode ([#73](https://github.com/alsiola/open-supervisor/issues/73)) ([d76a817](https://github.com/alsiola/open-supervisor/commit/d76a817bbea98092bacb719c6c66defdae75782b))

### Bug Fixes

* **engine:** list issues labelled claimed with no session instead of skipping them silently ([#71](https://github.com/alsiola/open-supervisor/issues/71)) ([c7d597c](https://github.com/alsiola/open-supervisor/commit/c7d597c5e14510cafaa92f6fa2587632cc35793c)), closes [#70](https://github.com/alsiola/open-supervisor/issues/70)
* **toolbelt:** report the PR that agent pr create made when the host answers 5xx ([#77](https://github.com/alsiola/open-supervisor/issues/77)) ([dd51ba1](https://github.com/alsiola/open-supervisor/commit/dd51ba115e5d2dd5d600f83bb9b30867ab2b710e))
* **worktree:** clear landed issues' worktrees and tell an agent when its worktree is gone ([e44185e](https://github.com/alsiola/open-supervisor/commit/e44185e8dd0e1b0575a5175be596b82fbde9b0a2))

## [1.4.0](https://github.com/alsiola/open-supervisor/compare/v1.3.0...v1.4.0) (2026-10-26)

### Features

* **engine:** hand off every cold session to a fresh one and end the handoff trial ([#69](https://github.com/alsiola/open-supervisor/issues/69)) ([da4727d](https://github.com/alsiola/open-supervisor/commit/da4727d587988005ecffcd82ab43772cca155e4d))
* **toolbelt:** add agent pr edit to change a PR's title and body ([#67](https://github.com/alsiola/open-supervisor/issues/67)) ([1b5107d](https://github.com/alsiola/open-supervisor/commit/1b5107d81a2151130a6d9cbcf727ed1adfc1b3cf)), closes [#66](https://github.com/alsiola/open-supervisor/issues/66)

## [1.3.0](https://github.com/alsiola/open-supervisor/compare/v1.2.1...v1.3.0) (2026-10-25)

### Features

* **toolbelt:** add agent task to run long commands past the turn and the issue ([#65](https://github.com/alsiola/open-supervisor/issues/65)) ([7df2456](https://github.com/alsiola/open-supervisor/commit/7df24562cec920cacdaf38e21b2fdf68fb55b136)), closes [#58](https://github.com/alsiola/open-supervisor/issues/58)
* **worktree:** refuse a new worktree on a full disk and sweep spare ones ([#63](https://github.com/alsiola/open-supervisor/issues/63)) ([3dcf60c](https://github.com/alsiola/open-supervisor/commit/3dcf60cc9f6b15c66fdd4d96b211fff2d2d1824c))

### Bug Fixes

* **engine:** wait for the checks the base branch requires before reporting a pass ([#64](https://github.com/alsiola/open-supervisor/issues/64)) ([c37edf1](https://github.com/alsiola/open-supervisor/commit/c37edf144e784324604040b1705a384f9d7b4586)), closes [#59](https://github.com/alsiola/open-supervisor/issues/59)
* **github:** fall back to the bot token and to git when rate limited ([#61](https://github.com/alsiola/open-supervisor/issues/61)) ([de775ef](https://github.com/alsiola/open-supervisor/commit/de775efd36362ce8ccd7d8217d84e42c60947a0e))
* **worktree:** create the .local/ scratch folder in new worktrees ([#62](https://github.com/alsiola/open-supervisor/issues/62)) ([265fe98](https://github.com/alsiola/open-supervisor/commit/265fe98b849746a0c67de5b71bf2135cb0ae68e9)), closes [#56](https://github.com/alsiola/open-supervisor/issues/56)

## [1.2.1](https://github.com/alsiola/open-supervisor/compare/v1.2.0...v1.2.1) (2026-10-25)

### Bug Fixes

* **playbooks:** keep sweep and triage body files out of the checkout ([#54](https://github.com/alsiola/open-supervisor/issues/54)) ([f904597](https://github.com/alsiola/open-supervisor/commit/f90459784d91f1a1b505a7565d33c1eed0ea8a8e))

## [1.2.0](https://github.com/alsiola/open-supervisor/compare/v1.1.0...v1.2.0) (2026-10-24)

### Features

* **engine:** watch the host's cpu load, memory and disk space ([#51](https://github.com/alsiola/open-supervisor/issues/51)) ([e1a09f8](https://github.com/alsiola/open-supervisor/commit/e1a09f8f873675f68244188bd82962c26f15f6aa))
* **github:** send conditional requests and pause on rate limits ([#53](https://github.com/alsiola/open-supervisor/issues/53)) ([85bf37e](https://github.com/alsiola/open-supervisor/commit/85bf37edf1e29025d1315c22ed22577ad142fbcb))

## [1.1.0](https://github.com/alsiola/open-supervisor/compare/v1.0.1...v1.1.0) (2026-10-24)

### Features

* **engine:** ask the same blind feedback question after both arms of the handoff experiment ([#26](https://github.com/alsiola/open-supervisor/issues/26)) ([8abdffa](https://github.com/alsiola/open-supervisor/commit/8abdffaa843fb04e2aedc2e1de867701b1837578))
* **engine:** retry a turn the usage limit stopped once the limit lifts ([#33](https://github.com/alsiola/open-supervisor/issues/33)) ([8923d2f](https://github.com/alsiola/open-supervisor/commit/8923d2f97e6562d080ce0d46fa918d358191c797))
* **engine:** wake agents on events with agent wait ([#28](https://github.com/alsiola/open-supervisor/issues/28)) ([f527dcb](https://github.com/alsiola/open-supervisor/commit/f527dcbca325b75cecf6c7cd2922f30dcd5fa4d5))
* **playbooks:** keep agents from commenting on each other's issues without cause ([#45](https://github.com/alsiola/open-supervisor/issues/45)) ([811806d](https://github.com/alsiola/open-supervisor/commit/811806d41e9b6cbb36a0ce0b33344e8e3066aaff))
* **toolbelt:** add agent attachment to upload and download comment files ([#47](https://github.com/alsiola/open-supervisor/issues/47)) ([c90662a](https://github.com/alsiola/open-supervisor/commit/c90662a9d916bfa6fe3b701f65037cb94e662a7c)), closes [#39](https://github.com/alsiola/open-supervisor/issues/39)
* **triage:** file open-supervisor causes on its tracker when it is watched ([#36](https://github.com/alsiola/open-supervisor/issues/36)) ([f34e750](https://github.com/alsiola/open-supervisor/commit/f34e750044a0d737b9bc8ce20ef95d99eba71691))

### Bug Fixes

* **engine:** hold an issue on a runAt marker in its body without the scheduled label ([#31](https://github.com/alsiola/open-supervisor/issues/31)) ([8bf7c69](https://github.com/alsiola/open-supervisor/commit/8bf7c69a7e0c38601c120e3385d95581e35a5d71))
* **engine:** pass on other agents' comments and end dropped issues' trials ([#20](https://github.com/alsiola/open-supervisor/issues/20)) ([b1b8021](https://github.com/alsiola/open-supervisor/commit/b1b80210199a1b670b4d65422b496cdc25f1ad0b))
* **engine:** re-copy a worktree's listed files before every turn ([#49](https://github.com/alsiola/open-supervisor/issues/49)) ([c5ec9f2](https://github.com/alsiola/open-supervisor/commit/c5ec9f29165cf1ca58b4cbe07e16ca01265c362a))
* **engine:** take the status label off while a turn runs ([#24](https://github.com/alsiola/open-supervisor/issues/24)) ([f532b44](https://github.com/alsiola/open-supervisor/commit/f532b4422e0f32cbc0de1e998625319ed57c10c9))
* **github:** find an issue's PRs from its timeline, not the search API ([#46](https://github.com/alsiola/open-supervisor/issues/46)) ([6b706ec](https://github.com/alsiola/open-supervisor/commit/6b706ec209a604d0da2a172b3178397e8ddcec9f))
* **jobs:** fast-forward the main checkout before a job runs in it ([#22](https://github.com/alsiola/open-supervisor/issues/22)) ([5584bf8](https://github.com/alsiola/open-supervisor/commit/5584bf8f79f728fc1bfbf0c7b0bd572b674b60d2)), closes [#21](https://github.com/alsiola/open-supervisor/issues/21)
* **jobs:** load jobs added to a project's .open-supervisor.yaml without a restart ([#48](https://github.com/alsiola/open-supervisor/issues/48)) ([b695804](https://github.com/alsiola/open-supervisor/commit/b6958046415ed2f0407112818e190085856b5231)), closes [#37](https://github.com/alsiola/open-supervisor/issues/37)
* **worktree:** stop processes whose working directory is in a removed worktree ([#43](https://github.com/alsiola/open-supervisor/issues/43)) ([a1b5617](https://github.com/alsiola/open-supervisor/commit/a1b5617f7558ad776d43d07ff2b55d71f089a740))

## [1.0.1](https://github.com/alsiola/open-supervisor/compare/v1.0.0...v1.0.1) (2026-10-22)

### Bug Fixes

* **engine:** deliver other agents' comments posted through a bot app ([#19](https://github.com/alsiola/open-supervisor/issues/19)) ([81a55f1](https://github.com/alsiola/open-supervisor/commit/81a55f1bd833541d7b8f070c6a23fa9644718ba2))

## [1.0.0](https://github.com/alsiola/open-supervisor/compare/v0.4.0...v1.0.0) (2026-10-22)

### ⚠ BREAKING CHANGES

* `agent screenshots` and the open-supervisor-screenshots
branch are gone, and work-issue no longer asks for screenshots or warns
about a shared local database. Projects that want either should say so in
their own rules or in .open-supervisor/playbooks/work-issue.md.

Co-authored-by: claudesworth[bot] <342356163+claudesworth[bot]@users.noreply.github.com>
Co-authored-by: Claude Opus 5.5 <noreply@anthropic.com>

### Features

* **engine:** hand off cold sessions to a fresh one, as an a/b test ([#18](https://github.com/alsiola/open-supervisor/issues/18)) ([85e5838](https://github.com/alsiola/open-supervisor/commit/85e583899aaba165633486fb11df3d2a1cb868c7)), closes [#17](https://github.com/alsiola/open-supervisor/issues/17)
* loosen the coupling to one way of working ([#15](https://github.com/alsiola/open-supervisor/issues/15)) ([ef3891c](https://github.com/alsiola/open-supervisor/commit/ef3891c33676bebcff15cbda075e454a6a2a4475))

### Bug Fixes

* **claudecode:** count a resumed turn's own cost and tokens, not the session's running total ([#16](https://github.com/alsiola/open-supervisor/issues/16)) ([bd0bb5a](https://github.com/alsiola/open-supervisor/commit/bd0bb5afcb3ec244e2d5a161b51f575cc02d6b7d))

## [0.4.0](https://github.com/alsiola/open-supervisor/compare/v0.3.0...v0.4.0) (2026-10-21)

### Features

* agents report the problems they work around, and a daily triage acts on them ([#12](https://github.com/alsiola/open-supervisor/issues/12)) ([d66ad28](https://github.com/alsiola/open-supervisor/commit/d66ad2809517b9bb38388941a67df6881eff3983)), closes [#11](https://github.com/alsiola/open-supervisor/issues/11)

## [0.3.0](https://github.com/alsiola/open-supervisor/compare/v0.2.2...v0.3.0) (2026-10-21)

### Features

* **tui:** run jobs from a j picker and drop job hotkeys ([#10](https://github.com/alsiola/open-supervisor/issues/10)) ([30af7db](https://github.com/alsiola/open-supervisor/commit/30af7db0fcb3002300f350d1b6011fda497a96c5))

## [0.2.2](https://github.com/alsiola/open-supervisor/compare/v0.2.1...v0.2.2) (2026-10-21)

### Bug Fixes

* **worktree:** skip setup when none of its watched files is in the checkout ([#8](https://github.com/alsiola/open-supervisor/issues/8)) ([c3cd22a](https://github.com/alsiola/open-supervisor/commit/c3cd22a4c59eb5ad087639e592786312e5b8d9f9))
