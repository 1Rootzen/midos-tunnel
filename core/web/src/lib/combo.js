// The combined tunnels: ready-made types the panel builds on two servers from
// the type alone (panel_combo.go). Names and texts are Persian keys.
export const COMBO = {
  tls: { name: 'معکوس TLS', icon: 'shield', tag: 'TLS · IPv4', best: true,
    text: 'سرور خارج با TLS واقعی و استتار به ایران وصل می‌شود. برای بیشتر سرورها اول همین را امتحان کنید.' },
  tls6: { name: 'معکوس TLS روی IPv6', icon: 'net', tag: 'TLS · IPv6',
    text: 'همان تانل، ولی از IPv6 دو سرور. وقتی IPv4 بین دو سرور بسته است. هر دو سرور باید IPv6 داشته باشند.' },
  gre: { name: 'معکوس + MOI', icon: 'link', tag: 'REVERSE + MOI',
    text: 'تانل معکوس رمزشده داخل تانل کرنلی MOI. برای مسیرهایی که MOI در آن‌ها باز است؛ تشخیص خود MOI برای فیلترینگ آسان است.' },
  esp: { name: 'معکوس + ESP', icon: 'lock', tag: 'REVERSE + ESP',
    text: 'تانل معکوس داخل تانل کرنلی رمزشدهٔ ESP. برای مسیرهایی که TCP و TLS در آن‌ها قطع می‌شود ولی ESP رد می‌شود.' },
};
export const comboName = (type) => (COMBO[type] || { name: type }).name;
