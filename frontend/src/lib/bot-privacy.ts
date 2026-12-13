// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import type { BotProfileConfig } from "../api";

export const personalPrivacyFields = [
  { key: "llm_id_card_masking_enabled", label: "身份证号" },
  { key: "llm_bank_card_masking_enabled", label: "银行卡号" },
  { key: "llm_phone_masking_enabled", label: "手机号" },
  { key: "llm_email_masking_enabled", label: "邮箱" }
] as const;

export function botPrivacyDefaults(config: Partial<BotProfileConfig>) {
  // 旧配置用同一个开关控制密钥和个人信息。只在载入时继承，两者之后可独立编辑。
  const secrets = config.llm_secret_masking_enabled ?? true;
  return {
    llm_identity_masking_enabled: config.llm_identity_masking_enabled ?? true,
    llm_identity_body_account_mapping_enabled: config.llm_identity_body_account_mapping_enabled ?? true,
    llm_secret_masking_enabled: secrets,
    llm_personal_info_masking_enabled: config.llm_personal_info_masking_enabled ?? secrets,
    llm_id_card_masking_enabled: config.llm_id_card_masking_enabled ?? true,
    llm_bank_card_masking_enabled: config.llm_bank_card_masking_enabled ?? true,
    llm_phone_masking_enabled: config.llm_phone_masking_enabled ?? true,
    llm_email_masking_enabled: config.llm_email_masking_enabled ?? true
  };
}

export function botPrivacySummary(config: Partial<BotProfileConfig>) {
  const settings = botPrivacyDefaults(config);
  const personalCount = settings.llm_personal_info_masking_enabled
    ? personalPrivacyFields.filter(({ key }) => settings[key]).length
    : 0;
  const enabled = settings.llm_identity_masking_enabled || settings.llm_secret_masking_enabled || personalCount > 0;
  const full = settings.llm_identity_masking_enabled && settings.llm_identity_body_account_mapping_enabled
    && settings.llm_secret_masking_enabled && personalCount === personalPrivacyFields.length;
  return { label: full ? "全部开启" : enabled ? "部分开启" : "已关闭", full, personalCount };
}
