/**
 * 中文语言包。
 *
 * key 是「命名空间.元素」两层，命名空间按页面切（monitor / groups / ...），
 * 通用文案统一放 common，避免每个页面各写一份「加载中...」。
 *
 * 两条规矩，改文案时别破：
 * 1. 带变量的整句放这里、用 {name} 占位。绝对不要在外面拼 `'消息 ' + n + ' 条'`，
 *    中英文语序不同，拼出来的英文一定是错的。
 * 2. 单位跟着数量变的（1 account / 2 accounts），用 `|` 分段：
 *    `'account | accounts'` 第一段给 1，第二段给其余。中文不区分，写一段就行。
 */
export default {
  common: {
    loading: '加载中...',
    refresh: '刷新',
    refreshing: '刷新中',
    collapse: '收起',
    hasRecords: '有记录',
    noData: '无数据',
    waiting: '等待接收消息...',
    unknown: '未知',
    cancel: '取消',
    save: '保存',
    edit: '编辑',
    delete: '删除',
    // 会话卡前面的类型标记，只看 groups.type
    chatKind: {
      private: '私聊',
      group: '群聊',
    },
    unassignedAccount: '未归属账号',
    unknownAccount: '未知账号',
    // 群卡片和会话卡片共用的一组字段名
    stat: {
      messages: '消息数',
      members: '已收录成员',
      lastActive: '最近活动',
      monitorAccount: '监控账号',
    },
  },

  // 接口层兜底文案。正常情况下后端会带着翻好的 msg 过来，这里只在
  // 拿不到信封时用：断网、网关回了 HTML、或者后端漏带了 msg。
  api: {
    unauthorized: '未授权，请重新登录',
    httpError: '接口请求失败（HTTP {status}）',
    unknown: '未知错误，请稍后重试',
    network: '网络连接失败，请检查网络后重试',
    pprofHttp: 'pprof {name} 返回 HTTP {status}',
    pprofBinary: 'pprof {name} 未返回二进制数据',
  },

  // 顶栏和底部 tab
  nav: {
    monitor: '聊天记录',
    alerts: '报警',
    diagnostics: '诊断',
    groupSettings: '机器人与群',
    projects: '项目',
    groups: '群列表',
    messages: '消息详情',
    brandSub: '海豚智章 · 监控面板',
  },

  login: {
    title: '海豚智章',
    subtitle: 'Dolphin Mind · 监控面板',
    username: '账号',
    password: '密码',
    submit: '登录',
    submitting: '登录中...',
    usernameRequired: '请输入账号',
    passwordRequired: '请输入密码',
    failed: '登录失败',
  },

  monitor: {
    alerts: {
      none: '暂无报警',
      count: '报警 {count} 条',
      expandMore: '展开 {count} 条',
      showDetail: '看现场',
      hideDetail: '收起现场',
      global: '全局',
    },
    overview: {
      // 前面是大号数字，所以单位单独成段；带 count 是为了管英文单复数
      accountUnit: '个账号 | 个账号',
      convUnit: '个会话在监控 | 个会话在监控',
    },
    logout: '退出',
    mode: {
      byAccount: '按账号',
      byChat: '按群',
    },
    ws: {
      live: '有数据',
      idle: '等消息',
      statChats: '群 / 会话',
      statActive: '有消息',
      statMessages: '消息总数',
      chatList: '群列表',
      chatCount: '{count} 个',
    },
    group: {
      messages: '消息',
      // 和群列表、详情页同一个口径：数的是说过话或被 @ 过的人，不是群的真实人数
      members: '已收录成员',
      emptyOwn: '该账号还没有群数据',
      reading: '读取中...',
      expandAll: '展开全部 {count} 个群',
    },
    foot: {
      lastActive: '最近活动 {time}',
      fullList: '完整列表 ›',
    },
    empty: {
      accounts: '还没有账号在监控',
      chats: '还没有任何会话记录',
    },
  },

  alerts: {
    summary: {
      unit: '条报警 | 条报警',
      showing: '显示最近 {count} 条',
    },
    empty: {
      title: '暂无报警',
      hint: '窗口太小、节点重试超限这类异常会记在这里',
    },
    action: {
      detail: '看现场',
      hide: '收起现场',
    },
    ownerGlobal: '全局',
    // kind 是写库时定的分类码，值本身不翻译，只有展示这层翻
    kind: {
      windowTooSmall: '窗口太小，放弃回复',
      deadLetter: '{node} 节点重试超限，已隔离',
    },
  },

  groups: {
    mode: {
      byAccount: '按监控账号',
      all: '全部列表',
    },
    workspace: {
      meta: '{groups} 群 · {messages} 条',
    },
    account: {
      meta: '{groups} 群 · {messages} 条',
    },
    empty: {
      own: '该账号暂无群数据',
      config: '暂未配置群组，请到「机器人与群」里打开群开关',
      all: '还没有任何会话记录',
    },
  },

  messages: {
    header: {
      workspace: '工作空间：{name}',
      account: '接收账号：{name}',
      // QQ 官方没有成员列表接口，这个数是说过话或被 @ 过的人，不是群的真实人数
      members: '已收录成员 {count} 人',
      total: '{count} 条消息',
      partial: '共 {total} 条，显示最近 {shown} 条',
      // 群名后面跟群号，全角括号中文里更协调
      labeled: '{name}（{id}）',
    },
    senderBot: '机器人',
    // 后端把图片段渲染进正文时用的占位，前端按它认出每张图的位置
    imagePlaceholder: '[图片]',
    // 消息正文里 [图片] 占位后面补的图库描述
    imageWithNote: '[图片：{note}]',
    empty: '该群暂无消息记录',
  },

  diagnostics: {
    card: {
      goroutines: 'goroutine',
      heap: '堆占用',
      gc: 'GC 次数',
      uptime: '已运行',
    },
    toolbar: {
      auto: '自动 10s',
      stopAuto: '停止自动',
    },
    goroutines: {
      title: 'goroutine 按栈顶函数分组',
      count: '{total} 个 / {groups} 组',
    },
    dump: {
      expand: '展开完整栈',
      collapse: '收起完整栈',
      copy: '复制',
      copied: '已复制完整栈',
      truncated: '栈较长，仅显示前 {size}（完整内容可复制）',
    },
    pprofOff: {
      title: 'pprof 未开启',
      body: '上面的 goroutine 分组不依赖它。要看 heap / block / mutex 等 profile，或下载 profile 用 go tool pprof 出火焰图，需在 config.yaml 设置 runtime.enable_pprof: true 后重启。',
    },
    profile: {
      title: 'profile 文本视图',
    },
    download: {
      title: '下载',
      hint: '用 go tool pprof -http=:8081 文件路径 看火焰图',
      done: '已下载 {file}',
      h5Only: '下载仅 H5 端支持',
    },
  },

  groupSettings: {
    subtitle: '所有机器人和群的消息都会接收落库；只有打开开关的群才会推给 Agent。新群默认「普通聊天 / 任务功能」都关闭，只留档不回复。',
    summary: {
      accounts: '机器人账号 {count}',
      groups: '群 {count}',
      mapped: '已关联项目 {count}',
    },
    workspace: {
      meta: '{groups} 个群 · {chat} 个开启普通聊天',
    },
    account: {
      title: '账号级设置：{name}',
      recordOnly: '只记录不回复',
      desc: '打开「只记录不回复」后，本账号下的所有群只入库 / 缓存 / 打标签，不回复、不主动接话；被 {\'@\'} 时只回固定话术。主备双号时给备用号打开。',
    },
    group: {
      unnamed: '未命名群',
      stateNormal: '正常回复',
      stateTaskOnly: '仅任务指令',
      stateArchiveOnly: '只留档',
      syncHint: '群内 #启动 / #关闭 与开关写同一个字段',
      chatLabel: '普通聊天',
      chatHint: '{\'@\'} 机器人后走聊天 Agent；关闭后消息只入库，不回复',
      taskLabel: '任务功能',
      taskHint: '允许 #新建任务 / #修改任务 / #开始任务 等任务指令进入 super agent',
      admins: '管理指令管理员',
      project: '所属项目',
      dispatchAdmins: '派活管理员',
      session: '根会话 harness_session_id',
      noProject: '未关联',
      noDispatch: '—',
      unrestrained: '未限制',
      noAdmins: '未配置（无人可执行管理指令）',
      sessionEmpty: '未建立',
      everyone: '所有人',
      editAdmins: '编辑管理指令管理员',
      mapProject: '关联项目',
      changeProject: '更换项目 / 派活管理员',
      unmap: '移出项目',
      empty: '这个机器人账号下还没有群。收到群消息后会自动出现在这里。',
    },
    toast: {
      chatOn: '「{name}」普通聊天已开启',
      chatOff: '「{name}」普通聊天已关闭（只留档）',
      taskOn: '「{name}」任务功能已开启',
      taskOff: '「{name}」任务功能已关闭',
      recordOn: '{name} 已设为「只记录不回复」',
      recordOff: '{name} 已恢复正常回复',
      adminsSaved: '管理指令管理员已保存',
      mapped: '「{name}」已关联到项目「{project}」',
      unmapped: '「{name}」已移出项目',
    },
    adminsModal: {
      title: '管理指令管理员',
      who: '谁可以执行 #启动 / #关闭 / #切换人格 等管理指令',
      all: '本群所有人（*）',
      some: '指定成员',
      memberLabel: '选择管理员',
      selectPlaceholder: '请选择本群成员（可多选）',
      selectedCount: '已选 {count} 人',
      searchPlaceholder: '搜索昵称或用户 ID',
      noDbMembers: '本群暂无已收录成员，成员在群里发言后会自动出现在这里',
      noMatch: '没有匹配的成员',
      notInMembers: '不在成员表',
      help: '选项来自本群已收录成员（members 表），可多选，不再手动填写 user_id / openid。',
      allChip: '本群所有人（含以后进群的人）',
      noMembers: '还没有选择成员',
      needMember: '指定成员模式下至少选择一位成员，或选择「本群所有人」',
      tip: '「派活管理员」（谁能发 #新建任务 / #修改任务 等任务指令）在群卡片「关联项目」里单独维护，两套名单不合并。',
      groupInfo: '{group} · {workspace}',
    },
    mapModal: {
      title: '关联项目',
      groupInfo: '{group} · {workspace}',
      projectLabel: '所属项目',
      projectPlaceholder: '请选择项目…',
      projectHelp: '只列出活跃项目；归档项目不能映射新群。',
      projectOption: '{name}（{id}）',
      workspaceLabel: '机器人账号',
      groupLabel: '群',
      groupPlaceholder: '请选择群…',
      dispatchLabel: '派活管理员（不选 = 无人可派活）',
      dispatchPlaceholder: '请选择本群成员（可多选）',
      dispatchPickGroup: '请先选择群',
      dispatchHelp: '从本群已收录成员中选择，可多选；选择「本群所有人」表示本群所有人都可派活 / 修改 / 批准。',
      allMembers: '本群所有人（*）',
      noDispatch: '未配置（无人可派活）',
      pickProject: '请选择一个活跃项目',
      pickGroup: '请选择要关联的群',
    },
  },

  projects: {
    subtitle: '项目是 super agent 的业务归属：配置知识来源与云文档发布方式，再把「机器人 × 群」关联到项目上；同一平台同一个群只能映射给一个机器人账号。',
    newButton: '新建项目',
    showArchived: '显示已归档项目',
    status: {
      active: '活跃',
      archived: '已归档',
    },
    card: {
      archive: '归档',
      mappedTitle: '已映射群（{count}）',
      mapGroup: '关联群',
      dispatch: '派活管理员：{value}',
      dispatchNone: '无人可派活',
      dispatchAll: '所有人（*）',
      noMap: '还没有群关联到这个项目。点「关联群」选择「机器人 × 群」。',
      goConfig: '去配置',
    },
    knowledge: {
      label: '知识来源 · knowledge',
      none: '未配置',
      localDocs: '本地文档',
      rag: 'RAG 服务',
      credential: '凭证引用：{ref}',
      repo: '代码仓库',
      repoRef: '分支/标签：{ref}',
      repoPath: '子目录：{path}',
      repoCredToken: '仓库鉴权：HTTPS Token（{user}）',
      repoCredSsh: '仓库鉴权：SSH 私钥',
    },
    publish: {
      label: '产物发布 · publish',
      none: '未配置',
      feishu: '飞书文档',
      tencent: '腾讯文档',
      folder: '文件夹',
      folderEmpty: '未填',
      scope: '权限范围：{scope}',
      scopeTenant: '租户内可读',
      scopeAssigned: '仅指定成员可读',
    },
    empty: '还没有项目。点右上角「新建项目」创建第一个项目，再到「机器人与群」里把群关联过来。',
    toast: {
      archived: '项目「{name}」已归档（其群映射不再算活跃）',
      deleted: '项目「{name}」已删除',
      saved: '项目「{name}」已保存',
      created: '项目「{name}」已创建',
      unmapped: '「{name}」已移出项目',
      idExists: '项目 ID {id} 已存在',
    },
    confirmDelete: {
      title: '删除项目',
      content: '确定删除项目「{name}」吗？它的群映射也会一并解除。',
    },
    modal: {
      createTitle: '新建项目',
      editTitle: '编辑项目',
      idLabel: '项目 ID',
      idPlaceholder: '留空自动生成，例如 proj_7f3a91c2',
      idHelp: '字母、数字、下划线、短横线；新建时可留空自动生成，创建后不可修改。',
      nameLabel: '项目名称',
      namePlaceholder: '例如：MindLeap 产品文档',
      descLabel: '项目描述',
      descPlaceholder: '这个项目做什么、给谁看（可选）',
      knowledgeLabel: '知识来源（knowledge）',
      knowNone: '不配置',
      knowLocal: '本地文档',
      knowRag: 'RAG 服务',
      localPathLabel: '本地 docs 目录路径',
      localPathPlaceholder: 'D:/repo/mindleap-docs',
      ragBaseLabel: 'RAG base_url',
      ragBasePlaceholder: 'https://rag.example.com',
      ragCredLabel: '凭证引用名（credential_ref，可选）',
      ragCredPlaceholder: 'rag_mindleap',
      ragCredHelp: '只存引用名，真实密钥由服务端另行管理。',
      repoLabel: '代码仓库地址（repo_url，可选）',
      repoPlaceholder: 'https://git.example.com/team/repo.git',
      repoHelp: '独立于知识类型：同步时用 git 浅克隆到项目工作区 code/ 目录，支持 HTTPS / SSH / git@host:path / 本机绝对路径；不要内嵌 token 或密码。',
      repoRefLabel: '分支 / 标签 / 提交（repo_ref，可选）',
      repoRefPlaceholder: '留空使用仓库默认分支，例如 main',
      repoRefHelp: '指定要同步的分支、标签或提交引用；留空跟随仓库默认分支。',
      repoPathLabel: '仓库内子目录（repo_path，可选）',
      repoPathPlaceholder: '留空同步整个仓库，例如 docs',
      repoPathHelp: '只同步仓库内的指定子目录并保留该路径，例如 docs 对应 code/docs；留空同步整个仓库。',
      repoAuthLabel: '仓库鉴权（repo_credential，可选）',
      repoAuthNone: '无鉴权',
      repoAuthToken: 'HTTPS Token',
      repoAuthSsh: 'SSH 私钥',
      repoAuthHelp: '私有仓库按项目单独配置凭据；保存后不再回显密钥，只显示是否已配置。',
      repoTokenUserLabel: '用户名（可选）',
      repoTokenUserPlaceholder: '留空默认 oauth2',
      repoTokenLabel: 'Token / 密码',
      repoTokenPlaceholder: 'ghp_xxx / glpat-xxx / 访问令牌',
      repoTokenSavedPlaceholder: '已保存，留空保持不变',
      repoTokenHelp: '同步时通过临时 git credential helper 注入，不写进 repo_url，也不出现在命令行参数里；建议使用 https:// 地址（http:// 会明文传输）。',
      repoKeyLabel: 'SSH 私钥',
      repoKeyPlaceholder: '-----BEGIN OPENSSH PRIVATE KEY-----\n...\n-----END OPENSSH PRIVATE KEY-----',
      repoKeySavedPlaceholder: '已保存私钥，留空保持不变；如需更换请粘贴新私钥',
      repoKeyHelp: '请使用无口令的专用 deploy key；同步时临时写入仅当前用户可读的 0600 文件，结束后立即删除。',
      publishLabel: '产物发布（publish）',
      publishNone: '不配置',
      publishFeishu: '飞书文档（feishu_docs）',
      publishTencent: '腾讯文档（tencent_docs）',
      scopeTenantOption: '租户内可读（tenant_readable）',
      scopeAssignedOption: '仅指定成员可读（assigned_only）',
      folderLabel: '共享文件夹 token（folder_token）',
      folderPlaceholder: 'fldcnXk92...',
      folderHelp: '项目产物发布到该云文档文件夹，并按上面的权限范围设置访问权限。',
      save: '保存项目',
      errBadId: '项目 ID 只能包含字母、数字、下划线和短横线',
      errNameRequired: '请填写项目名称',
      errPathRequired: '本地文档需要填写 docs 目录路径',
      errBaseRequired: 'RAG base_url 需要以 http:// 或 https:// 开头',
      errProjectMissing: '项目不存在',
      errRepoUrlRequired: '配置仓库鉴权前请先填写代码仓库地址',
      errRepoTokenRequired: 'HTTPS Token 鉴权需要填写 Token 或密码',
      errRepoKeyRequired: 'SSH 私钥鉴权需要填写私钥内容',
    },
  },
}
