// GlowFX v8: TexFx-style glow without TexFx. Re-draws the part over its own finished pixels (depth EQUAL) and ADDS
//   trmap G * x151 to the glow channel of the G-buffer (o1.w) and trmap B * y151 to the bloom channel (o4.x).
// Blend = additive, write masks leave every other channel alone (GlowFX.ini [CustomShaderGlowBuf]).
// Same sampling as TexFx (offset 1,1, default sampler), so the look stays the same.
Texture2D<float4> trmap : register(t101);
Texture1D<float4> IniParams : register(t120);
SamplerState smp : register(s15);
cbuffer cb0 : register(b0) { float4 cb0[512]; }

void main(float4 v0 : SV_Position0, float4 v1 : COLOR0, float4 v2 : TEXCOORD0, float4 v3 : TEXCOORD1,
          float4 v4 : TEXCOORD2, float4 v5 : TEXCOORD3, float4 v6 : TEXCOORD4, float4 v7 : TEXCOORD5,
          float4 v8 : TEXCOORD6, float4 v9 : TEXCOORD12, float4 v10 : TEXCOORD13, float4 v11 : TEXCOORD14,
          float4 v12 : TEXCOORD15, uint ff : SV_IsFrontFace0, out float4 o1 : SV_Target1, out float4 o4 : SV_Target4)
{
    // two-sided character PS: back faces use the second UV when cb0[N].w is set (N = w151)
    bool useB = IniParams[151].z != 0 && ff == 0 && cb0[(uint)IniParams[151].w].w != 0;
    float2 uv0 = useB ? v10.zw : v10.xy;
    float4 t = trmap.Sample(smp, uv0, int2(1, 1));
    float g = t.y * IniParams[151].x, b = t.z * IniParams[151].y;
    if (g + b <= 0) discard;
    o1 = float4(0, 0, 0, g);
    o4 = float4(b, 0, 0, 0);
}
