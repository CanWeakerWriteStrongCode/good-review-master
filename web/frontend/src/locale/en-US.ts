/**
 * English language pack.
 *
 * Same key structure as zh-CN.ts — the two files are compared key by key in
 * src/locale/__tests__/parity.test.ts, so adding a key here means adding it
 * there too.
 *
 * Note on plurals: Chinese writes one form and vue-i18n uses it for every
 * count; English needs `singular | plural`, with the count passed to t().
 */
export default {
  common: {
    loading: 'Loading...',
    refresh: 'Refresh',
    refreshing: 'Refreshing',
    collapse: 'Show less',
    hasRecords: 'Has data',
    noData: 'No data',
    waiting: 'Waiting for messages...',
    unknown: 'Unknown',
    cancel: 'Cancel',
    save: 'Save',
    edit: 'Edit',
    delete: 'Delete',
    // type tag in front of each chat card, taken from groups.type
    chatKind: {
      private: 'DM',
      group: 'Group',
    },
    unassignedAccount: 'Unassigned account',
    unknownAccount: 'Unknown account',
    // field labels shared by chat cards and group cards
    stat: {
      messages: 'Messages',
      members: 'Known members',
      lastActive: 'Last active',
      monitorAccount: 'Account',
    },
  },

  // Fallbacks for the API layer. Normally the backend sends a translated
  // msg; these are only used when no envelope arrives (offline, an HTML error
  // page from a proxy, or a missing msg).
  api: {
    unauthorized: 'Session expired, please sign in again',
    httpError: 'Request failed (HTTP {status})',
    unknown: 'Something went wrong, please try again later',
    network: 'Network unavailable, please check your connection',
    pprofHttp: 'pprof {name} returned HTTP {status}',
    pprofBinary: 'pprof {name} did not return binary data',
  },

  // Top bar and bottom tab bar
  nav: {
    monitor: 'Chat History',
    alerts: 'Alerts',
    diagnostics: 'Diagnostics',
    groupSettings: 'Bots & Groups',
    projects: 'Projects',
    groups: 'Chats',
    messages: 'Messages',
    brandSub: 'Dolphin Mind · Dashboard',
  },

  login: {
    title: 'Dolphin Mind',
    subtitle: 'Operations dashboard',
    username: 'Username',
    password: 'Password',
    submit: 'Sign in',
    submitting: 'Signing in...',
    usernameRequired: 'Enter your username',
    passwordRequired: 'Enter your password',
    failed: 'Sign-in failed',
  },

  monitor: {
    alerts: {
      none: 'No alerts',
      count: '{count} alerts',
      expandMore: 'Show {count}',
      showDetail: 'Details',
      hideDetail: 'Hide',
      global: 'Global',
    },
    overview: {
      accountUnit: 'account | accounts',
      convUnit: 'conversation monitored | conversations monitored',
    },
    logout: 'Sign out',
    mode: {
      byAccount: 'By account',
      byChat: 'By chat',
    },
    ws: {
      live: 'Live',
      idle: 'Idle',
      statChats: 'Chats',
      statActive: 'With messages',
      statMessages: 'All messages',
      chatList: 'Chats',
      chatCount: '{count}',
    },
    group: {
      messages: 'Msgs',
      // Same wording as the group list and message detail: it counts people who
      // spoke up or were mentioned, not the real group size.
      members: 'Known members',
      emptyOwn: 'No chats for this account yet',
      reading: 'Loading...',
      expandAll: 'Show all {count}',
    },
    foot: {
      lastActive: 'Last active {time}',
      fullList: 'Full list ›',
    },
    empty: {
      accounts: 'No accounts are being monitored yet',
      chats: 'No conversations recorded yet',
    },
  },

  alerts: {
    summary: {
      unit: 'alert | alerts',
      showing: 'Showing latest {count}',
    },
    empty: {
      title: 'No alerts',
      hint: 'Dropped replies and node retries land here',
    },
    action: {
      detail: 'Details',
      hide: 'Hide',
    },
    ownerGlobal: 'Global',
    // kind is a stored classification code; only the display layer is translated
    kind: {
      windowTooSmall: 'Context window too small, reply dropped',
      deadLetter: '{node} node retries exhausted, quarantined',
    },
  },

  groups: {
    mode: {
      byAccount: 'By account',
      all: 'All chats',
    },
    workspace: {
      meta: '{groups} chats · {messages} msgs',
    },
    account: {
      meta: '{groups} chats · {messages} msgs',
    },
    empty: {
      own: 'No chats for this account',
      config: 'No chats configured. Turn on group switches under Bots & Groups',
      all: 'No conversations recorded yet',
    },
  },

  messages: {
    header: {
      workspace: 'Workspace: {name}',
      account: 'Receiving account: {name}',
      // QQ Official has no member-list API: this counts people who spoke up or
      // were mentioned, not the real group size.
      members: '{count} known member | {count} known members',
      total: '{count} message | {count} messages',
      partial: '{total} total, showing latest {shown}',
      labeled: '{name} ({id})',
    },
    senderBot: 'Bot',
    // Doesn't translate: the backend always writes the Chinese placeholder into
    // message content, so matching it is what keeps the notes in place.
    imagePlaceholder: '[图片]',
    imageWithNote: '[image: {note}]',
    empty: 'No messages in this chat',
  },

  diagnostics: {
    card: {
      goroutines: 'goroutines',
      heap: 'Heap in use',
      gc: 'GC runs',
      uptime: 'Uptime',
    },
    toolbar: {
      auto: 'Auto 10s',
      stopAuto: 'Stop auto',
    },
    goroutines: {
      title: 'Goroutines grouped by top frame',
      count: '{total} total / {groups} groups',
    },
    dump: {
      expand: 'Show full stacks',
      collapse: 'Hide full stacks',
      copy: 'Copy',
      copied: 'Full stacks copied',
      truncated: 'Stacks are long; showing the first {size} (copy for the full text)',
    },
    pprofOff: {
      title: 'pprof is off',
      body: 'The goroutine grouping above does not need it. To read heap / block / mutex profiles, or to download one and build a flame graph with go tool pprof, set runtime.enable_pprof: true in config.yaml and restart.',
    },
    profile: {
      title: 'Profile text view',
    },
    download: {
      title: 'Download',
      hint: 'Flame graph: go tool pprof -http=:8081 profile-file',
      done: 'Downloaded {file}',
      h5Only: 'Downloading works on H5 only',
    },
  },

  groupSettings: {
    subtitle: 'Messages from every bot and group are received and stored; only groups with switches on are pushed to an Agent. New groups default to both switches off (archive only, no reply).',
    summary: {
      accounts: 'Bot accounts {count}',
      groups: 'Groups {count}',
      mapped: 'Mapped to projects {count}',
    },
    workspace: {
      meta: '{groups} groups · {chat} with chat on',
    },
    account: {
      title: 'Account settings: {name}',
      recordOnly: 'Record only',
      desc: 'When on, every group under this account only stores messages, updates the cache and tags images: no replies and no proactive messages; mentions get a fixed notice. Turn it on for the standby account in a primary-standby setup.',
    },
    group: {
      unnamed: 'Unnamed group',
      stateNormal: 'Replies on',
      stateTaskOnly: 'Task commands only',
      stateArchiveOnly: 'Archive only',
      syncHint: '#start / #stop in the group writes the same field as this switch',
      chatLabel: 'Chat',
      chatHint: 'Mention the bot to run the chat Agent; off = store messages without replying',
      taskLabel: 'Tasks',
      taskHint: 'Allow #new task / #revise task / #start task commands to reach the super agent',
      admins: 'Command admins',
      project: 'Project',
      dispatchAdmins: 'Dispatch admins',
      session: 'Root session harness_session_id',
      noProject: 'Not linked',
      noDispatch: '—',
      unrestrained: 'Unrestricted',
      noAdmins: 'Not configured (nobody can run command admins)',
      sessionEmpty: 'Not created',
      everyone: 'Everyone',
      editAdmins: 'Edit command admins',
      mapProject: 'Link project',
      changeProject: 'Change project / dispatch admins',
      unmap: 'Unlink from project',
      empty: 'No groups under this bot account yet. New groups appear here after their first message.',
    },
    toast: {
      chatOn: 'Chat turned on for {name}',
      chatOff: 'Chat turned off for {name} (archive only)',
      taskOn: 'Tasks turned on for {name}',
      taskOff: 'Tasks turned off for {name}',
      recordOn: '{name} is now record-only',
      recordOff: '{name} is replying again',
      adminsSaved: 'Command admins saved',
      mapped: '{name} linked to project {project}',
      unmapped: '{name} unlinked from its project',
    },
    adminsModal: {
      title: 'Command admins',
      who: 'Who can run #start / #stop / switch persona and other admin commands',
      all: 'Everyone in this group (*)',
      some: 'Specific members',
      memberLabel: 'Choose admins',
      selectPlaceholder: 'Select group members (multiple)',
      selectedCount: '{count} selected',
      searchPlaceholder: 'Search name or user ID',
      noDbMembers: 'No known members yet; members will appear here after they speak in this group',
      noMatch: 'No matching members',
      notInMembers: 'Not in member table',
      help: 'Options come from known members of this group (members table). Select one or more; manual user_id / openid entry is no longer needed.',
      allChip: 'Everyone in this group (including future members)',
      noMembers: 'No members selected',
      needMember: 'Select at least one member, or choose Everyone in this group',
      tip: 'Dispatch admins (who can send #new task / #revise task and other task commands) are edited separately under Link project on the group card; the two lists are independent.',
      groupInfo: '{group} · {workspace}',
    },
    mapModal: {
      title: 'Link project',
      groupInfo: '{group} · {workspace}',
      projectLabel: 'Project',
      projectPlaceholder: 'Choose a project...',
      projectHelp: 'Only active projects are listed; archived projects cannot receive new groups.',
      projectOption: '{name} ({id})',
      workspaceLabel: 'Bot account',
      groupLabel: 'Group',
      groupPlaceholder: 'Choose a group...',
      dispatchLabel: 'Dispatch admins (empty = nobody can dispatch)',
      dispatchPlaceholder: 'Select group members (multiple)',
      dispatchPickGroup: 'Choose a group first',
      dispatchHelp: 'Select one or more known members of this group; choose Everyone in this group to allow all members to dispatch, revise and approve.',
      allMembers: 'Everyone in this group (*)',
      noDispatch: 'Not configured (nobody can dispatch)',
      pickProject: 'Choose an active project',
      pickGroup: 'Choose a group to link',
    },
  },

  projects: {
    subtitle: 'A project is what a super agent belongs to: configure knowledge sources and cloud doc publishing, then link bots × groups to it. A given group under the same platform can only be mapped to one bot account.',
    newButton: 'New project',
    showArchived: 'Show archived projects',
    status: {
      active: 'Active',
      archived: 'Archived',
    },
    card: {
      archive: 'Archive',
      mappedTitle: 'Mapped groups ({count})',
      mapGroup: 'Link group',
      dispatch: 'Dispatch admins: {value}',
      dispatchNone: 'Nobody',
      dispatchAll: 'Everyone (*)',
      noMap: 'No groups linked to this project yet. Click Link group to pick a bot × group.',
      goConfig: 'Configure',
    },
    knowledge: {
      label: 'Knowledge source · knowledge',
      none: 'Not configured',
      localDocs: 'Local docs',
      rag: 'RAG service',
      credential: 'Credential ref: {ref}',
      repo: 'Code repo',
      repoRef: 'Ref: {ref}',
      repoPath: 'Subdirectory: {path}',
      repoCredToken: 'Repo auth: HTTPS Token ({user})',
      repoCredSsh: 'Repo auth: SSH key',
    },
    publish: {
      label: 'Artifact publishing · publish',
      none: 'Not configured',
      feishu: 'Feishu Docs',
      tencent: 'Tencent Docs',
      folder: 'Folder',
      folderEmpty: 'Not set',
      scope: 'Permission: {scope}',
      scopeTenant: 'Readable by tenant',
      scopeAssigned: 'Readable by assigned members only',
    },
    empty: 'No projects yet. Click New project at the top right to create one, then link groups under Bots & Groups.',
    toast: {
      archived: 'Project {name} archived (its group mappings no longer count as active)',
      deleted: 'Project {name} deleted',
      saved: 'Project {name} saved',
      created: 'Project {name} created',
      unmapped: '{name} unlinked from its project',
      idExists: 'Project ID {id} already exists',
    },
    confirmDelete: {
      title: 'Delete project',
      content: 'Delete project {name}? Its group mappings will also be removed.',
    },
    modal: {
      createTitle: 'New project',
      editTitle: 'Edit project',
      idLabel: 'Project ID',
      idPlaceholder: 'Leave empty to auto-generate, e.g. proj_7f3a91c2',
      idHelp: 'Letters, digits, underscore and hyphen; may be left empty on creation, cannot be changed later.',
      nameLabel: 'Project name',
      namePlaceholder: 'e.g. MindLeap product docs',
      descLabel: 'Description',
      descPlaceholder: 'What this project does and who it is for (optional)',
      knowledgeLabel: 'Knowledge source (knowledge)',
      knowNone: 'None',
      knowLocal: 'Local docs',
      knowRag: 'RAG service',
      localPathLabel: 'Local docs directory',
      localPathPlaceholder: 'D:/repo/mindleap-docs',
      ragBaseLabel: 'RAG base_url',
      ragBasePlaceholder: 'https://rag.example.com',
      ragCredLabel: 'Credential reference (credential_ref, optional)',
      ragCredPlaceholder: 'rag_mindleap',
      ragCredHelp: 'Only the reference name is stored; the secret itself is managed by the server.',
      repoLabel: 'Code repository URL (repo_url, optional)',
      repoPlaceholder: 'https://git.example.com/team/repo.git',
      repoHelp: 'Independent of knowledge type: synced with a shallow git clone into the project workspace code/ directory. Supports HTTPS / SSH / git@host:path / local absolute paths; do not embed tokens or passwords.',
      repoRefLabel: 'Branch / tag / commit (repo_ref, optional)',
      repoRefPlaceholder: 'Leave empty for the default branch, e.g. main',
      repoRefHelp: 'Branch, tag or commit to sync; leave empty to follow the repository default branch.',
      repoPathLabel: 'Subdirectory in repository (repo_path, optional)',
      repoPathPlaceholder: 'Leave empty for the whole repository, e.g. docs',
      repoPathHelp: 'Sync only this subdirectory while keeping its path, e.g. docs maps to code/docs; leave empty to sync the whole repository.',
      repoAuthLabel: 'Repository auth (repo_credential, optional)',
      repoAuthNone: 'None',
      repoAuthToken: 'HTTPS Token',
      repoAuthSsh: 'SSH key',
      repoAuthHelp: 'Private repository credentials are stored per project. Saved secrets are never echoed back; only whether one is configured is shown.',
      repoTokenUserLabel: 'Username (optional)',
      repoTokenUserPlaceholder: 'Defaults to oauth2',
      repoTokenLabel: 'Token / password',
      repoTokenPlaceholder: 'ghp_xxx / glpat-xxx / access token',
      repoTokenSavedPlaceholder: 'Saved; leave empty to keep it',
      repoTokenHelp: 'Injected via a temporary git credential helper at sync time; never written into repo_url or command-line arguments. Prefer https:// (http:// sends it in clear text).',
      repoKeyLabel: 'SSH private key',
      repoKeyPlaceholder: '-----BEGIN OPENSSH PRIVATE KEY-----\n...\n-----END OPENSSH PRIVATE KEY-----',
      repoKeySavedPlaceholder: 'Key saved; leave empty to keep it, or paste a new key to replace it',
      repoKeyHelp: 'Use a passphrase-free deploy key. It is written to a 0600 temp file for the sync and deleted right after.',
      publishLabel: 'Artifact publishing (publish)',
      publishNone: 'None',
      publishFeishu: 'Feishu Docs (feishu_docs)',
      publishTencent: 'Tencent Docs (tencent_docs)',
      scopeTenantOption: 'Readable by tenant (tenant_readable)',
      scopeAssignedOption: 'Assigned members only (assigned_only)',
      folderLabel: 'Shared folder token (folder_token)',
      folderPlaceholder: 'fldcnXk92...',
      folderHelp: 'Artifacts are published to this cloud drive folder and granted the permission scope above.',
      save: 'Save project',
      errBadId: 'Project ID may only contain letters, digits, underscore and hyphen',
      errNameRequired: 'Enter a project name',
      errPathRequired: 'Local docs requires a docs directory path',
      errBaseRequired: 'RAG base_url must start with http:// or https://',
      errProjectMissing: 'Project does not exist',
      errRepoUrlRequired: 'Enter the code repository URL before configuring repository auth',
      errRepoTokenRequired: 'HTTPS Token auth requires a token or password',
      errRepoKeyRequired: 'SSH key auth requires a private key',
    },
  },
}
